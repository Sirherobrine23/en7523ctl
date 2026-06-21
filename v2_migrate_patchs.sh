#!/bin/bash
ROOT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" &>/dev/null && cd .. && pwd)
cd "$ROOT_DIR"
echo Root dir: $ROOT_DIR

# Repositories
KERNEL_REPOSITORY=https://sirherobrine23.com.br/airoha_en7523/kernel.git
KERNEL_REPOSITORY_UPSTREAM=https://github.com/gregkh/linux.git

# Paths
MAIN_KERNEL=linux
BACKPORT_KERNEL=linux_backport
OPENWRT=openwrt

OPENWRT_PATH="$ROOT_DIR/${OPENWRT}"
MAIN_KERNEL_PATH="$ROOT_DIR/${MAIN_KERNEL}"
BACKPORT_KERNEL_PATH="$ROOT_DIR/${BACKPORT_KERNEL}"
PATCHER_PATH="$ROOT_DIR/tmp_patcher"

EN7523_PATCHER_GREPE='airoha_[ae]n7523_'
alias grep_en7523_patches="grep -E '$EN7523_PATCHER_GREPE'"
EN7523_BRANCH_PREFIX='airoha_en7523'

function CUT_STRING() {
  awk '{$1=$1;print}' "$@"
}

KERNEL_VERSION=$(cat "$OPENWRT_PATH/target/linux/airoha/Makefile" | grep KERNEL_PATCHVER | grep -v TEST | cut -d '=' -f2 | head -1 | CUT_STRING)
KERNEL_REVISION=$(cat "$OPENWRT_PATH/target/linux/generic/kernel-${KERNEL_VERSION}" | grep "LINUX_VERSION-" | cut -d= -f2 | CUT_STRING)
KERNEL_VERSION_FULL="${KERNEL_VERSION}${KERNEL_REVISION}"

KERNEL_VERSION_TESTING=$(cat "$OPENWRT_PATH/target/linux/airoha/Makefile" | grep KERNEL_TESTING_PATCHVER | cut -d '=' -f2 | head -1 | CUT_STRING)
if [[ ! -z "$KERNEL_VERSION_TESTING" ]]; then
  KERNEL_REVISION_TESTING=$(cat "$OPENWRT_PATH/target/linux/generic/kernel-${KERNEL_VERSION_TESTING}" | grep "LINUX_VERSION-" | cut -d= -f2 | CUT_STRING)
  KERNEL_VERSION_FULL_TESTING="${KERNEL_VERSION_TESTING}${KERNEL_REVISION_TESTING}"
fi

echo "Kernel version: v$KERNEL_VERSION_FULL"
if [[ -n "$KERNEL_VERSION_TESTING" ]]; then
  echo "Migration testing kernel version: v$KERNEL_VERSION_FULL_TESTING"
  KERNEL_VERSION="$KERNEL_VERSION_TESTING"
  KERNEL_REVISION="$KERNEL_REVISION_TESTING"
  KERNEL_VERSION_FULL="$KERNEL_VERSION_FULL_TESTING"
  echo "Using testing kernel version for migration: v$KERNEL_VERSION_FULL"
fi

function apply_kernel_patch() {
  local i="$1"
  if [ -d "${i}" ]; then
    echo "Ignoring subdirectory ${i}"
    return 0
  fi
  echo "Applying ${i} using am: "
  git am -3 ${i}
  if [ $? == 0 ]; then
    return 0
  fi
  git am --abort
  echo
  echo
  echo "Fail on apply patch with git am, continue with manual patch"
  echo
  echo

  echo "Applying ${i} using ${type}: "
  git apply -p1 -3 $i
  if [ $? != 0 ]; then
    echo
    echo
    echo "Patch failed! Please fix $i!"
    echo
    echo
    return 1
  fi
  git add . && git commit -m "Applied patch $(basename $i)"
  return $?
}

function apply_patch_file_to_branch() {
  local kernel_branch=$1
  local patch_file="$2"
  local reset_branch=$3
  if [[ -z "$kernel_branch" ]]; then
    echo "Set Kernel Branch"
  fi

  if [[ -z "$patch_file" ]]; then
    echo "Set patch file source"
  fi

  if [[ -z "$reset_branch" ]]; then
    reset_branch=1
  fi

  echo
  echo "Appling patch from $kernel_branch"
  git switch $kernel_branch || (
    git switch airoha_en7523
    git switch -c $kernel_branch
  )

  if [[ $reset_branch -eq 1 ]]; then
    git reset --hard airoha_en7523
  fi

  apply_kernel_patch $patch_file
  if [[ $? != 0 ]]; then
    git add -A && git stash && git stash drop
    echo
    echo Apply patch manualy
    echo
    local SHELL_EXEC=${SHELL:-bash}
    FILE_PATCH="$patch_file" $SHELL_EXEC
    return $?
  fi
}

function en7523_sync_to_kernel() {
  cd "$MAIN_KERNEL_PATH"
  git fetch -ap

  git branch -a | sed 's|*| |g' | grep -v 'remotes/origin' | CUT_STRING | grep -v '_backup' | grep airoha_en7523 | while IFS= read -r kernel_branch; do
    git checkout "$kernel_branch"
    git branch --set-upstream-to="origin/$kernel_branch" "$kernel_branch"
    git reset --hard "remotes/origin/$kernel_branch"
    git pull
    echo
    echo
  done
}

function export_en7523_patch() {
  local kernel="$1"
  local output="$2"
  local temp_folder=""

  if [[ -z "$kernel" ]]; then
    echo "Set git kernel source"
    exit 1
  fi

  if [[ -z "$output" ]]; then
    echo "Set openwrt patch target"
    exit 1
  fi

  local max_patch_num=0
  local highest=$(find "${output}" -maxdepth 1 -name "[0-9]*.patch" 2>/dev/null |
    grep -vE 'airoha_[ea]n7523_' |
    sed -E 's|.*/([0-9]+)-.*|\1|' |
    sort -rn | head -n1)

  if [ -n "$highest" ]; then
    max_patch_num=$((10#$highest))
    max_patch_num=$(((max_patch_num / 10 + 1) * 10))
    ((max_patch_num--))
  fi

  echo Start patch prefix: $((max_patch_num + 1)), Highest: ${highest}
  find "${output}" -maxdepth 1 -name "[0-9]*-airoha_[ae]n7523_*.patch" -print -delete
  for brancher in $(git -C "${kernel}" branch --format='%(refname:short)' |
    grep -E '^airoha_[ae]n7523_' | grep -v '_backup'); do
    local clean_branch="${brancher#airoha_[ae]n7523_}"

    temp_folder="/tmp/airoha/en7523_${brancher}"
    rm -rf "${temp_folder}"
    mkdir -p "${temp_folder}"
    git -C "${kernel}" format-patch \
      -s \
      -o "${temp_folder}" \
      "airoha_en7523...${brancher}" >/dev/null

    ((max_patch_num++))
    for patch_file in $(ls -v "${temp_folder}"/*.patch 2>/dev/null); do
      [ -e "$patch_file" ] || continue
      local original_name=$(basename "$patch_file")
      local formatted_num=$(printf "%03d" "$max_patch_num")
      local commit_msg=$(echo "$original_name" | sed -E 's/^[0-9]+-//')
      local patch_seq=$(echo "$original_name" | grep -oE '^[0-9]+')
      patch_seq=$((10#$patch_seq))
      local formatted_patch_seq=$(printf "%02d" "$patch_seq")
      local new_patch_name="${formatted_num}-${formatted_patch_seq}-airoha_en7523_${clean_branch}-${commit_msg}"
      mv "$patch_file" "${output}/${new_patch_name}"
    done
    rm -rf "${temp_folder}"
  done
  rm -rf "/tmp/airoha"

  # echo "Openwrt refresh patcher"
  # cd -- $(git -C "$output" rev-parse --show-toplevel)
  # make target/linux/clean
  # make target/linux/refresh V=s && git add -A
}

function sort_patches() {
  ls 2>/dev/null | grep -E '^[0-9]+(-[0-9]+)?' | sort -t '-' -k 1,1n -k 2,2n
}

# 0 == From main kernel with format-patch
# 1 == Openwrt patchers
PATCHER_SOURCE=0
IGNORE_GENERIC=0

function main() {
  if [[ ! -d "$BACKPORT_KERNEL_PATH" ]]; then
    echo "Cloning kernel repository..."
    git clone --depth 1 -b "v${KERNEL_VERSION_FULL}" "${KERNEL_REPOSITORY_UPSTREAM}" "$BACKPORT_KERNEL_PATH"
  fi

  # Clening worktree
  cd $BACKPORT_KERNEL_PATH
  git am --abort
  git add -A && git stash && git stash drop

  # Apply openwrt patchers
  if [[ ! "$IGNORE_GENERIC" -eq 1 ]]; then
    # Restore tag version
    git switch -c airoha_en7523 || (
      git switch airoha_en7523
      git reset --hard $(git tag | head -n1)
    )

    for patchdir in ${OPENWRT_PATH}/target/linux/generic/{backport,pending,hack}-${KERNEL_VERSION}; do
      files_patches=$(cd "${patchdir}" && sort_patches)
      for patch_file in $files_patches; do
        i="${patchdir}/${patch_file}"
        [[ "$(basename $i | cut -d- -f3)" =~ ^"airoha_en7523_" ]] && continue
        [[ "$(basename $i | cut -d- -f3)" =~ ^"airoha_an7523_" ]] && continue
        apply_kernel_patch ${i}
      done
    done
    cp -rf ${OPENWRT_PATH}/target/linux/generic/files/* ./

    # Target patchers
    patchdir="${OPENWRT_PATH}/target/linux/airoha/patches-${KERNEL_VERSION}"
    files_patches=$(cd "${patchdir}" && sort_patches)
    for patch_file in $files_patches; do
      i="${patchdir}/${patch_file}"
      [[ "$(basename $i | cut -d- -f3)" =~ ^"airoha_en7523_" ]] && continue
      [[ "$(basename $i | cut -d- -f3)" =~ ^"airoha_an7523_" ]] && continue
      apply_kernel_patch ${i}
    done

    git add -A && git commit -m "Generic Files"
  fi

  if [[ "$PATCHER_SOURCE" -eq 0 ]]; then
    echo "Migration patcher from linux repo"
    echo

    [[ -d "$PATCHER_PATH" ]] && rm -rfv "$PATCHER_PATH"
    mkdir -p "$PATCHER_PATH"

    # Migrate patcher
    for kernel_branch in $(git -C "$MAIN_KERNEL_PATH" branch -a | sed 's|*| |g' | grep -v 'remotes/origin' | grep airoha_en7523 | tail -n +2 | CUT_STRING); do
      tempFile="$PATCHER_PATH/${kernel_branch}.am"
      git -C "$MAIN_KERNEL_PATH" format-patch --stdout "airoha_en7523...$kernel_branch" >"$tempFile"

      if [[ $(stat -c%s "$tempFile") -eq 0 ]]; then
        git switch $kernel_branch || (
          git switch airoha_en7523
          git switch -c $kernel_branch
        )
        if [[ $reset_branch -eq 1 ]]; then
          git reset --hard airoha_en7523
        fi
        continue
      fi
      apply_patch_file_to_branch "$kernel_branch" "$tempFile" 1
    done
  elif [[ "$PATCHER_SOURCE" -eq 1 ]]; then
    echo "Using en7523 openwrt patchers"
    echo

    patchdir=${OPENWRT_PATH}/target/linux/airoha/patches-${KERNEL_VERSION}
    files_patches=$(cd "${patchdir}" && sort_patches)

    branches_reset=$(cd "${patchdir}" && sort_patches | cut -d- -f3 | grep -E 'airoha_(a|e)n7523_' | uniq)
    for branch_name in $branches_reset; do
      (git switch $branch_name && git reset --hard airoha_en7523) || (
        git switch airoha_en7523
        git switch -c $branch_name
      )
    done

    for patch_file in $files_patches; do
      KERNEL_BRANCH="$(basename $patch_file | cut -d- -f3)"
      i="${patchdir}/${patch_file}"
      [[ ! "$KERNEL_BRANCH" =~ ^"airoha_an7523_" ]] && continue
      [[ ! "$KERNEL_BRANCH" =~ ^"airoha_en7523_" ]] && continue
      apply_patch_file_to_branch "${KERNEL_BRANCH}" "${i}" 0
    done
  else
    echo "Unknown patcher source, skipping patch application"
    echo
    exit 1
  fi

  # Update repo
  git remote set-url origin "${KERNEL_REPOSITORY}"

  # Remove depth warning on push
  FILTER_BRANCH_SQUELCH_WARNING=1 git filter-branch -f --tag-name-filter cat -- --all

  if [[ "$PUSH_CODE" -eq 1 ]]; then
    git push -f --all
    git push --tags

    # -------------- Pull changes --------------
    en7523_sync_to_kernel

    # -------------- Sync to openwrt --------------
    export_en7523_patch "$MAIN_KERNEL_PATH" "${OPENWRT_PATH}/target/linux/airoha/patches-${KERNEL_VERSION}"
  fi
}

case "$1" in
"export")
  echo "Exporting the patches..."
  export_en7523_patch "$MAIN_KERNEL_PATH" "${OPENWRT_PATH}/target/linux/airoha/patches-${KERNEL_VERSION}"
  ;;
"export_new")
  echo "Exporting the patches..."
  export_en7523_patch "$BACKPORT_KERNEL_PATH" "${OPENWRT_PATH}/target/linux/airoha/patches-${KERNEL_VERSION}"
  ;;
"sync_kernels")
  echo "Synchronizing new_linux kernels to linux..."
  en7523_sync_to_kernel
  ;;
"main")
  main
  ;;
"help" | "-h" | "--help")
  echo "Use: $0 {export|main}"
  echo "  export: Only performs the export of patches to OpenWrt."
  echo "  main:   (Default) Runs the complete migration process."
  ;;
*)
  # Se nenhum comando for reconhecido ou estiver vazio, executa o main
  if [ -n "$1" ]; then
    echo "Unknown command: $1"
    echo "Running main by default..."
    sleep 2
  fi
  main
  ;;
esac
