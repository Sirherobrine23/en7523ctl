# Migração de patches

O backend usa o executável Git nativo. O antigo script `v2_migrate_patchs.sh` e
a descoberta de topic branches foram removidos.

- Kernel: migração e aplicação diretamente em `main_kernel`, na série
  `airoha_all`. A série atual é salva antes de reconstruir a base. O fetch da
  tag upstream usa profundidade 2; uma branch órfã parte do pai da tag,
  `git commit -C` cria o snapshot inicial e `git cherry-pick` reaplica o commit
  da versão. A branch resultante substitui `airoha_all`. Depois são aplicados
  os patches genéricos, os arquivos genéricos e os patches base do target.
  O limite fica em `v<versão-do-kernel>-openwrt`, seguido pela série salva ou
  pelos patches do OpenWrt com `--from-openwrt`. As tags upstream são preservadas.
- Removidos `backport_kernel`, `rewrite_history` e o uso de `git filter-branch`.
  Chaves antigas no JSON são ignoradas; `export --new` é um alias obsoleto de
  `export`. Não é mais necessário sincronizar outro checkout após o push.
- U-Boot: a versão upstream vem de `PKG_VERSION` ou de `--tag`. Os patches
  abaixo de `1000` são aplicados na branch da série e marcados pela tag
  `v<versão-do-U-Boot>-openwrt`. Depois são aplicados os patches do projeto;
  nenhuma branch de base é criada. A branch da série é `u_boot_branch` ou
  `airoha_all` na importação; a exportação usa a branch atual por padrão.
- O nome da tag de base segue uma regra fixa: a tag upstream mais `-openwrt`,
  como `v6.18.55-openwrt` e `v2026.07-openwrt`. Não há flags ou campos de
  configuração para escolher esse nome.
- A exportação usa a tag versionada mais próxima na cadeia first-parent. São
  aceitas tags leves e anotadas. A tag marca o último commit antes das alterações
  próprias; a exportação não move tags. Marca ausente causa erro, sem fallback
  para branches antigas, tags sem versão ou refs internas.
- Push/sync do kernel inclui as tags versionadas do OpenWrt, sem sobrescrever
  tags upstream não relacionadas.
- Ambos usam `git am -3`; patches sem cabeçalhos de email ou índices de blobs
  têm fallback para `git apply`. `manual_shell` abre `$SHELL` com `FILE_PATCH` e
  `PATCH_REPO` após falhas. A shell deve resolver e commitar antes de retornar 0.
- Exportação: percorre first-parent e gera mbox com os diffs de cada commit,
  incluindo merges contra o primeiro pai. `git mailsplit` separa as mensagens.
  Assim, resoluções de merge também são exportadas, com autor e mensagem.
- Nomes: `<grupo>-<sequência com quatro dígitos>-airoha_all-<assunto>.patch`.
  O grupo segue os patches base do kernel e é `1000` no U-Boot.
- Normalização: sem assinatura da versão do Git nem índices de blobs de texto;
  prefixos `a/` e `b/`, sem timestamps; renames viram remoção/criação.
  Dados e índices binários são preservados para Git, mas requerem instalação
  separada no OpenWrt, cujo `patch` não suporta `GIT binary patch`.
- Os nomes antigos são reconhecidos somente para importar sequencialmente e
  limpar exports obsoletos; não recriam branches antigas.
- Imports recusam alterações locais ou operações Git pendentes. Exports geram
  todos os arquivos antes de substituir a série anterior. A instalação mantém
  o fallback de cópia/rename atômico entre filesystems.
- Se a migração do kernel falhar, a série anterior permanece acessível em uma
  ref local `refs/en7523ctl/previous-*`, informada na saída de erro.

Veja os comandos e as opções atuais em [README.md](README.md).
