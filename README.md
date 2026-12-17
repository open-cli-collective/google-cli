# Google CLI

> **Unofficial:** `gro` and `grw` are independent open-source tools and are not affiliated with, sponsored by, or endorsed by Google. See the [Open CLI Collective Privacy Policy](https://github.com/open-cli-collective/.github/blob/main/privacy-policy.md) for their Google account data and local storage practices.

This repository builds two Google command-line tools from one Go module:

- `gro` reads and organizes Gmail, Calendar, Contacts, and Drive data without exposing destructive operations.
- `grw` is the read-write Google tool. Its mail, calendar, contacts, and Drive command trees extend `gro` with delete and restore, folder management, filters, the vacation responder, uploads, and resource creation, updates, moves, and deletion.

Both tools use the same configuration and keyring machinery, but register separate identities. Their configuration, tokens, environment variables, and keyring entries do not collide. `gro` requests only the scopes needed for its non-destructive surface; `grw` adds Gmail settings, permanent-delete access, Calendar event writes, Contacts writes, and full Drive access.

## Safety model

`gro` has no command path to send, trash, restore, or permanently delete data. Its compiled dependency graph cannot reach packages under `internal/rw` or `internal/rwcmd`. Tests in [`internal/architecture`](internal/architecture) enforce that boundary, allowlist its OAuth scopes, and scan its production graph for forbidden destructive API calls.

`grw mail delete` moves messages to Trash by default. Permanent deletion requires both `--permanent` and `--yes`. Every added write leaf other than read verbs supports `--dry-run` (`-n`).

`grw contacts delete` and `grw contacts group rm` ask for a typed confirmation unless `--yes` is given. Deleting a group never deletes its member contacts, and system groups such as `myContacts` and `starred` are refused.

## Install

### Homebrew

```bash
brew install open-cli-collective/tap/gro
brew install open-cli-collective/tap/grw
```

The existing tap aliases also resolve:

```bash
brew install open-cli-collective/tap/google-readonly
brew install open-cli-collective/tap/google-readwrite
```

Package registries know the tools as `google-readonly` and `google-readwrite`; the binaries are `gro` and `grw`.

### Chocolatey

```powershell
choco install google-readonly
choco install google-readwrite
```

### WinGet

```powershell
winget install OpenCLICollective.google-readonly
winget install OpenCLICollective.google-readwrite
```

### Release archives

Download the `gro` or `grw` archive for your operating system and architecture from [GitHub Releases](https://github.com/open-cli-collective/google-cli/releases), extract it, and place the binary on your `PATH`.

## Quick start

Every command that touches an account takes `--profile <name>`. There is no default profile and no "current" profile. A profile is one Google account: its token, OAuth client JSON, granted scopes, and Drive metadata cache.

```bash
gro profiles add work
gro --profile work init --credentials-file client.json
gro --profile work me
gro --profile work mail list
gro --profile work calendar today

grw profiles add work
grw --profile work init --credentials-file client.json
grw --profile work mail send <draft-id> --dry-run
grw --profile work mail delete --query "older_than:1y" --dry-run
grw --profile work calendar create --summary "Planning" --start 2026-10-01 --dry-run
grw --profile work contacts create --given-name Test --email t@example.com --dry-run
grw --profile work drive trash --query "name contains 'old'" --dry-run
```

The same desktop OAuth client may be reused by both tools for the same profile name, but each tool still asks for consent and stores its token under its own identity. An unconfigured profile never falls back to another profile's client or cache. Google Workspace administrators should start with [`WORKSPACE_ADMINS.md`](WORKSPACE_ADMINS.md).

## Profiles

| Command | Needs `--profile` | What it does |
| --- | --- | --- |
| `profiles list [--json]` | no | Names the configured profiles (`profile-list/v1` with `--json`). Reads `config.yml` only, never the keyring. |
| `profiles add <name>` | no | Adds a signed-out profile. Sign it in with `--profile <name> init`. |
| `profiles rename <from> <to>` | no | Renames a profile in `config.yml`. Its token keeps its keyring name; the entry records `credential_profile`, so macOS asks for no new grant. |
| `profiles remove <name> [--force]` | no | Deletes the profile's token, then its entry. Asks first; `--force` skips the question. |
| `--help`, `--version`, `help`, `completion` | no | |
| everything else, including `init`, `set-credential`, `config`, `me` and `refresh` | yes | |

Exit codes:

| Exit | When |
| --- | --- |
| 2 | `--profile` is missing (the error lists the configured profiles), names a profile that is not configured, or is not a valid name; `GOOGLE_READONLY_CREDENTIAL_REF` / `GOOGLE_READWRITE_CREDENTIAL_REF` is set without `--profile`; `profiles add` / `profiles rename` onto an existing profile name, or onto a credential segment another profile still holds; `profiles remove` without `--force` and without a terminal to ask on. |
| 1 | Any other failure, or a declined `profiles remove`. |

The retired selectors pick nothing. The top-level `credential_ref` in `config.yml` is ignored and dropped on the next save. `GOOGLE_READONLY_CREDENTIAL_REF` and `GOOGLE_READWRITE_CREDENTIAL_REF` are refused by name and their values are never read. `profiles use` is removed.

A profile named `default` is an ordinary profile: name it with `--profile default` like any other. To give it the name of the account it holds, run `gro profiles rename default <name>`; its token stays under its keyring name.

The token is stored under `<service>/<credential segment>` (`google-readonly/work`, `google-readwrite/work`). The segment is the profile's name unless the profile was renamed after it signed in. `credential_profile` is forward-only: a release from before 3.0 reads a renamed profile under its new name and finds no token, so before downgrading, rename the profile back to its segment. `profiles rename` prints this when it records `credential_profile`.

On macOS, each CLI reads and refreshes its tokens under its own Keychain identity.
Before running unattended jobs, run `gro --profile <name> me` or
`grw --profile <name> me` interactively for each profile you use. An existing
token or a CLI upgrade may require **Always Allow** for the corresponding binary.

A token stored before profiles existed (token.json, or the old login Keychain item) migrates only into the profile `default`. If another profile finds no token while such a token is still on disk, the error says so: run `gro profiles add default` if needed, `gro --profile default config test`, then `gro profiles rename default <name>`.

## Documentation

- [Development](docs/development.md)
- [Architecture](docs/architecture.md)
- [Golden principles](docs/golden-principles.md)
- [Add a read domain](docs/adding-a-domain.md)
- [Add a write surface](docs/adding-a-write-surface.md)
- [Standards index](STANDARDS.md)

## License

[MIT](LICENSE)
