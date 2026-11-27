# vaultui

Keep the values you paste into commands all day (cluster names, resource
groups, passwords, patterns) in one local list, and copy them without leaving
the terminal, using vim-style keys.

This is a productivity tool, not a password manager: the vault is a plain YAML
file with `0600` permissions. It lives on the local machine only. There is no
sync, no network access, and no data in this repo. A fresh install starts empty.

## Install

```sh
make install          # builds and copies to ~/.local/bin/vaultui
```

## Use

```sh
vaultui                      # open the list
vaultui get db-pw            # print a value; e.g. psql "password=$(vaultui get db-pw)"
vaultui ls                   # list entries (secrets shown as ****)
vaultui edit                 # edit the whole vault in $EDITOR, validated on save
vaultui --file ~/work.yaml   # use another vault (or set VAULTUI_FILE)
```

| Key | Action |
|---|---|
| `j`/`k`, `gg`/`G`, `Ctrl-d`/`Ctrl-u` | move |
| `/` | filter by name or group (`Enter` keep, `Esc` clear) |
| `y` | copy value, stay open |
| `Enter` | copy value and quit |
| `Y` | copy key name |
| `v` | show / hide a secret |
| `p` | paste the clipboard as the value of the row under the cursor |
| `u` / `Ctrl-r` | undo / redo (paste, edit, delete; for the current session) |
| `a` / `e` / `E` | add / edit in form / edit in `$EDITOR` |
| `dd` | delete (asks to confirm) |
| `?` | help |
| `q` / `Esc` | quit |

The add/edit form is modal, like nvim. It opens in **NORMAL** mode:

| Key | Action |
|---|---|
| `j` / `k` | move between fields |
| `i` `a` `A` / `I` / `S` `cc` | insert at end / at start / clear field and insert |
| `Esc` | back to NORMAL |
| `p` | paste the clipboard into the field |
| `Ctrl-n` / `Ctrl-p`, `Tab` | choose / accept a group suggestion while typing a group |
| `Space` | toggle secret (on the Secret field) |
| `Enter` / `:w` | save |
| `q` / `:q` / `:q!` | cancel (`:q!` discards unsaved changes) |

## Vault file

`~/.config/vaultui/vault.yaml` (the previous version is kept as `vault.yaml.bak`):

```yaml
entries:
  - name: aks-prod
    value: aks-westeu-prod-01
    group: prod
  - name: db-pw
    value: hunter2
    group: prod
    secret: true      # shown as **** in the list; still copied as-is
  - name: ca-cert
    value: |-
      -----BEGIN CERTIFICATE-----
      ...
```

Names are unique (ignoring case). Trailing newlines are stripped from values so
a paste never runs the command early.
