# Notas da migração Bash → Go

## Mapeamento

| Script Bash                      | Implementação Go                         |
| -------------------------------- | ---------------------------------------- |
| descoberta de `ROOT_DIR` e paths | `config.MigrationConfig` + `Normalize()` |
| leitura de `KERNEL_PATCHVER`     | `Manager.DetectKernelVersion()`          |
| `apply_kernel_patch`             | `Manager.ApplyKernelPatch()`             |
| `apply_patch_file_to_branch`     | `Manager.applyPatchToBranch()`           |
| `en7523_sync_to_kernel`          | `Manager.SyncKernels()`                  |
| `export_en7523_patch`            | `Manager.Export()`                       |
| `sort_patches`                   | `sortedPatches()`                        |
| `main`                           | `Manager.Run()`                          |

## Alterações intencionais

1. **Sem execução destrutiva implícita:** chamar o binário sem comando exibe ajuda; é necessário usar `migrate` ou `main`.
2. **Tag exata:** a branch base é resetada para `v<KERNEL_VERSION_FULL>`, não para o primeiro resultado de `git tag`.
3. **Histórico:** `rewrite_history` é rejeitado no modo puro `go-git`; a chamada original de `filter-branch` não possuía filtro de conteúdo.
4. **Push:** o force-push só é executado quando `push` está ativado.
5. **Conflitos:** os patches são analisados e aplicados em Go com `go-gitdiff`. A aplicação é estrita; com `manual_shell`, conflitos abrem `$SHELL` e exportam `FILE_PATCH`.
6. **Patches OpenWrt:** a seleção aceita branches `airoha_en7523_*` **ou** `airoha_an7523_*`. O script original continha dois testes negativos consecutivos que descartavam ambos os prefixos.
7. **Makefiles:** o parser aceita `=`, `:=`, `?=` e `+=`.
8. **Mbox:** os patches são gerados diretamente dos commits e trees pelo `go-git`; a série também é concatenada em `.am` sem invocar `git format-patch`.
9. **Worktree temporária:** reset e limpeza são feitos pela API de worktree do `go-git` antes da migração e após falhas de aplicação.
10. **Confinamento de paths:** a aplicação dos diffs usa `os.Root`; um patch não consegue escrever fora do worktree por `..` nem atravessando um symlink intermediário.

## Daemon serial

O daemon é independente da execução de migração. Cada porta configurada possui:

- reconexão automática;
- timeout de leitura para desligamento limpo;
- log persistente;
- buffer circular em memória;
- assinantes SSH não bloqueantes;
- uma única sessão de escrita por vez;
- opção `read_only` para bloquear escrita remota.

## Backend Git

- Não há chamadas a `git(1)` nem parsing da saída textual do Git.
- Refs, commits, trees, tags, fetch e push são manipulados por `go-git/v5`.
- A exportação percorre a cadeia first-parent entre `airoha_en7523` e cada topic branch; branches de patch devem permanecer lineares.
- Patches binários dependem de dados binários presentes no patch de entrada. A exportação de commits binários pelo encoder do `go-git` pode não equivaler a `git format-patch --binary`.
