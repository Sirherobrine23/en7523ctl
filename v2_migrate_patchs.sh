#!/bin/bash
ROOT_DIR=$( cd -- "$( dirname -- "${BASH_SOURCE[0]}" )" &> /dev/null && pwd )
cd "$ROOT_DIR"
echo Script dir: $ROOT_DIR

NEW_KERNEL=new_linux
OLD_KERNEL=linux
OPENWRT=openwrt

GIT_REPO=https://sirherobrine23.com.br/airoha_en7523/kernel.git
KERNEL_VERSION=6.12
KERNEL_REVISIOn=80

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
	cat ${i} | git apply -p1 -3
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
		FILE_PATCH="$patch_file" bash
		return $?
	fi
}

function an7523_sync_to_kernel() {
	cd "$ROOT_DIR/${OLD_KERNEL}"
	git fetch -ap

	git branch -a | sed 's|*| |g' | grep -v 'remotes/origin' | awk '{$1=$1;print}' | grep -v '_backup' | while IFS= read -r kernel_branch; do
		git checkout "$kernel_branch"
		git reset --hard "remotes/origin/$kernel_branch"
		git pull
		echo
		echo
	done
}

function export_an7523_patch() {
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
	local highest=$(find "${output}" -maxdepth 1 -name "[0-9]*.patch" 2>/dev/null | \
					grep -vE 'airoha_[ea]n7523_' | \
					sed -E 's|.*/([0-9]+)-.*|\1|' | \
					sort -rn | head -n1)

	if [ -n "$highest" ]; then
		max_patch_num=$((10#$highest))
		max_patch_num=$(( (max_patch_num / 10 + 1) * 10 ))
		((max_patch_num--))
	fi

	echo Start patch prefix: $((max_patch_num + 1)), Highest: ${highest}
	find "${output}" -maxdepth 1 -name "[0-9]*-airoha_en7523_*.patch" -print -delete
	for brancher in $(git -C "${kernel}" branch --format='%(refname:short)' | \
					  grep -E '^airoha_en7523_' | grep -v '_backup')
	do
		local clean_branch="${brancher#airoha_en7523_}"

		temp_folder="/tmp/airoha/en7523_${brancher}"
		rm -rf "${temp_folder}"
		mkdir -p "${temp_folder}"
		git -C "${kernel}" format-patch \
			-s \
			-o "${temp_folder}" \
			"airoha_en7523...${brancher}" > /dev/null

		((max_patch_num++))
		for patch_file in $(ls -v "${temp_folder}"/*.patch 2>/dev/null); do
			[ -e "$patch_file" ] || continue
			local original_name=$(basename "$patch_file")
			local formatted_num=$(printf "%03d" "$max_patch_num")
			local commit_msg=$(echo "$original_name" | sed -E 's/^[0-9]+-//')
			local patch_seq=$(echo "$original_name" | grep -oE '^[0-9]+')
			patch_seq=$((10#$patch_seq))
			local new_patch_name="${formatted_num}-${patch_seq}-airoha_en7523_${clean_branch}-${commit_msg}"
			mv "$patch_file" "${output}/${new_patch_name}"
		done
		rm -rf "${temp_folder}"
	done
	rm -rf "/tmp/airoha"
}

function main() {
	# Clening worktree
	cd $NEW_KERNEL
	git am --abort
	git add -A && git stash && git stash drop

	# Apply openwrt patchers
	if [[ -z "$IGNORE_GENERIC" ]]; then
		# Restore tag version
		git switch -c airoha_en7523 || (
			git switch airoha_en7523
			git reset --hard $(git tag | head -n1)
		)

		for patchdir in $ROOT_DIR/${OPENWRT}/target/linux/generic/{backport,pending,hack}-${KERNEL_VERSION} $ROOT_DIR/${OPENWRT}/target/linux/airoha/patches-${KERNEL_VERSION}
		do
			files_patches=$(cd "${patchdir}" && ls 2>/dev/null | grep -E '^[0-9]+(-[0-9]+)?' | sort -t '-' -k 1,1n -k 2,2n)
			for patch_file in $files_patches
			do
				i="${patchdir}/${patch_file}"
				[[ "$(basename $i | cut -d- -f3)" =~ ^"airoha_en7523_" ]] && continue
				apply_kernel_patch ${i}
			done
		done
		cp -rf $ROOT_DIR/${OPENWRT}/target/linux/generic/files/* ./
		git add -A && git commit -m "Generic Files"
	fi

	if [[ "$USE_PATCH_OPENWRT" -eq 1 ]]; then
		echo "Using en7523 openwrt patchers"
		echo

		patchdir=$ROOT_DIR/${OPENWRT}/target/linux/airoha/patches-${KERNEL_VERSION}
		files_patches=$(cd "${patchdir}" && ls 2>/dev/null | grep -E '^[0-9]+(-[0-9]+)?' | sort -t '-' -k 1,1n -k 2,2n)

		branches_reset=$(cd "${patchdir}" && ls 2>/dev/null | grep -E '^[0-9]+(-[0-9]+)?' | sort -t '-' -k 1,1n -k 2,2n | cut -d- -f3 | grep airoha_en7523_ | uniq)
		for branch_name in $branches_reset
		do
			(git switch $branch_name && git reset --hard airoha_en7523) || (
				git switch airoha_en7523
				git switch -c $branch_name
			)
		done

		for patch_file in $files_patches
		do
			KERNEL_BRANCH="$(basename $patch_file | cut -d- -f3)"
			i="${patchdir}/${patch_file}"
			[[ ! "$KERNEL_BRANCH" =~ ^"airoha_en7523_" ]] && continue
			apply_patch_file_to_branch "${KERNEL_BRANCH}" "${i}" 0
		done
	else
		echo "Migration patcher from linux repo"
		echo

		[[ -d $ROOT_DIR/tmp_patcher ]] && rm -rfv $ROOT_DIR/tmp_patcher
		mkdir $ROOT_DIR/tmp_patcher

		# Migrate patcher
		for kernel_branch in $(git -C "$ROOT_DIR/${OLD_KERNEL}" branch -a | sed 's|*| |g' | grep -v 'remotes/origin' | tail -n +2 | awk '{$1=$1;print}') ; do
			tempFile="$ROOT_DIR/tmp_patcher/${kernel_branch}.am"
			git -C "$ROOT_DIR/${OLD_KERNEL}" format-patch --stdout "airoha_en7523...$kernel_branch" > "$tempFile"
			apply_patch_file_to_branch "$kernel_branch" "$tempFile" 1
		done
	fi

	# Update repo
	git remote set-url origin "${GIT_REPO}"

	# Remove depth warning on push
	FILTER_BRANCH_SQUELCH_WARNING=1 git filter-branch -f --tag-name-filter cat -- --all

	if [[ "$PUSH_CODE" -eq 1 ]]; then
		git push -f --all
		git push --tags

		# -------------- Pull changes --------------
		an7523_sync_to_kernel

		# -------------- Sync to openwrt --------------
		export_an7523_patch "$ROOT_DIR/${OLD_KERNEL}" "$ROOT_DIR/${OPENWRT}/target/linux/airoha/patches-${KERNEL_VERSION}"
	fi
}

case "$1" in
	"export")
		echo "Exporting the patches..."
		export_an7523_patch "$ROOT_DIR/${OLD_KERNEL}" "$ROOT_DIR/${OPENWRT}/target/linux/airoha/patches-${KERNEL_VERSION}"
		;;
	"export_new")
		echo "Exporting the patches..."
		export_an7523_patch "$ROOT_DIR/${NEW_KERNEL}" "$ROOT_DIR/${OPENWRT}/target/linux/airoha/patches-${KERNEL_VERSION}"
		;;
	"sync_kernels")
		echo "Synchronizing new_linux kernels to linux..."
		an7523_sync_to_kernel
		;;
	"main")
		main
		;;
	"help"|"-h"|"--help")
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