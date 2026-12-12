# Architecture

The module produces a constrained binary (`gro`) and a write-capable binary (`grw`) from one package graph.

## Package graph

```text
cmd/gro
  -> internal/app/gro
       -> internal/cmd/{mail,calendar,contacts,drive,me}
            -> internal/api/<domain>
       -> internal/{auth,config,keychain,...}

cmd/grw
  -> internal/app/grw
       -> internal/rwcmd/mail
            -> internal/cmd/mail
            -> internal/rw/gmail
                 -> internal/api/gmail
       -> internal/rwcmd/calendar
            -> internal/cmd/calendar
            -> internal/rw/calendar
                 -> internal/api/calendar
       -> internal/rwcmd/contacts
            -> internal/cmd/contacts
            -> internal/rw/contacts
                 -> internal/api/contacts
       -> internal/rwcmd/drive
            -> internal/cmd/drive
            -> internal/rw/drive
                 -> internal/api/drive
       -> internal/{auth,config,keychain,...}
```

The dependency direction is deliberate:

- API packages do not import command packages.
- Read command packages depend on read API packages.
- Write clients in `internal/rw/<domain>` embed the corresponding concrete read client from `internal/api/<domain>`.
- Write commands in `internal/rwcmd/<domain>` compose the read command and add leaves; read packages never import write packages.
- `cmd/gro` cannot reach `internal/rw` or `internal/rwcmd` through its link graph.

Support packages such as `auth`, `bulk`, `config`, `keychain`, `output`, `sanitize`, `testutil`, and `view` stay under `internal` and are available to both applications where appropriate.

## Domain shape

An API package exposes a concrete `Client` and a `NewClient(context.Context)` constructor. The consuming command package owns the smallest exported interface it needs, a replaceable `ClientFactory`, and a `NewCommand()` constructor:

```text
internal/api/<domain>/Client
             ^
internal/cmd/<domain>/<Domain>Client + ClientFactory + NewCommand()
```

This interface-at-consumer shape keeps production construction direct and tests able to replace the factory with a function-field mock.

A write-enabled domain adds two layers:

```text
internal/rw/<domain>/Client
  embeds *internal/api/<domain>.Client

internal/rwcmd/<domain>/<Domain>Client
  embeds internal/cmd/<domain>'s client interface
  adds write methods, ClientFactory, and NewCommand()
```

The write `NewCommand()` starts with `internal/cmd/<domain>.NewCommand()` and attaches only the additional leaves. This guarantees that its read surface stays aligned.

## Application composition and identity

`cmd/gro/main.go` registers `internal/app/gro.Identity()` before running the `gro` root. That root composes setup/configuration and profile commands and all five read domains.

`cmd/grw/main.go` registers `internal/app/grw.Identity()` before running the `grw` root. That root composes setup/configuration and profile commands with the extended Gmail, Calendar, Contacts, and Drive commands.

Both identities drive the same config, cache, credential-reference, and keyring code. They use different directory names, environment-variable prefixes, and keyring namespaces.

## Profiles

Every command that touches an account needs `--profile <name>`; there is no default profile. `internal/rootutil` attaches cli-common's `profilecmd` (the persistent `--profile` flag and `profiles list|add|rename|remove`, backed by `internal/cmd/profiles.Host`) and calls `profilecmd.Check` first in each root's `PersistentPreRunE`. Check refuses a missing or unknown profile, and the retired `<SERVICE>_CREDENTIAL_REF`, with exit 2 before any keyring or network work. Only `help`, `completion`, `--version` and `profiles` run without a profile (cli-common also exempts root `version`, `info` and `self-update` commands, which these binaries do not have), plus any command marked `profilecmd.NoProfile`. The accepted profile is recorded with `keychain.Select(name, segment)`, where the segment comes from `config.ProfileSet().Segment`. Every `keychain.Open*`, `auth` and `cache` call reads that selection. With nothing selected they fail with `keychain.ErrNoProfile`; nothing falls back to a default.

`config.yml` keeps one entry per profile under `profiles:` (`config.ProfileConfig`, which embeds cli-common's `profile.Record`). A rename records `credential_profile`, so the token keeps its keyring name. Per-profile state is looked up through the credential ref and mapped back to the profile that holds that segment. The top-level `credential_ref` is read only to attribute legacy top-level `oauth_client_path` / `granted_scopes` to the profile they were written for, and is dropped on save. The one-time legacy token migration (`internal/keychain/migrate.go`: token.json and the old login Keychain / Secret Service item into the keyring) writes only into the `default` segment, the single account the CLI had before profiles existed. A command run as another profile that finds no token, while a legacy token is still on disk, says so and names `--profile default` (`keychain.LegacyTokenHint`).

Invocations run side by side, one per `--profile`, so every load-modify-save of `config.yml` holds the config write lock. The writers are `profiles add|rename|remove`, `init` recording a profile's OAuth client and scopes, and the one-time legacy migration. The lock is `config.LockConfig`: an exclusively created `config.yml.lock` beside `config.yml`, holding the holder's PID and a random token. The holder refreshes the file's modification time every 10 seconds, and release removes the file only if it still holds the holder's token. A lock not refreshed for 30 seconds was left by a crashed writer. Waiters take it over one at a time, under a `config.yml.lock.takeover` guard file, by renaming it aside rather than deleting it by path. `config.UpdateConfig` wraps the lock, a fresh load and the save, so a writer applies only its own change to what is on disk. The migration saves through it too, re-applying only its client association. The lock is not reentrant, and no caller holds it while the migration runs: `init` runs the migration before it locks. `profiles remove` holds the lock only to read the profile's segment and, after deleting the token unlocked, to drop the entry. It refuses if the profile changed in between, and treats a profile already removed as done.

Each profile owns its OAuth client JSON, granted scopes, token, and Drive cache; a client JSON may be reused across identities only for the same profile, while tokens and consent remain separate. `gro` requests its non-destructive multi-service scopes; `grw` requests Gmail write scopes, Calendar, Contacts, and Drive read/write scopes, and basic profile access.

## Structural enforcement

Tests live in `internal/architecture/architecture_test.go` unless noted:

| Test | Enforced rule |
| --- | --- |
| `TestDomainPackagesDefineClientInterface` | Every read/write command package owns an exported client interface. |
| `TestDomainPackagesHaveClientFactory` | Every command package exposes `ClientFactory`. |
| `TestDomainPackagesExportNewCommand` | Every domain command package exports `NewCommand()`. |
| `TestWriteCommandsExtendReadCommands` | Each write command preserves all read leaves and adds at least one write leaf. |
| `TestWriteClientsEmbedReadClients` | Each write API client embeds its read client. |
| `TestWriteCommandClientsEmbedReadCommandClients` | Each write command interface embeds its read command interface. |
| `TestWriteLeavesHaveDryRun` | Added mutating leaves expose boolean `--dry-run` (`-n`). |
| `TestPermanentWriteLeavesRequireYes` | Any leaf with `--permanent` also has `--yes`. |
| `TestResourceLeavesHaveNoJSONFlag` and `TestResourceLeaf_RejectsJSON_EndToEnd` | Resource leaves are text-only. |
| `TestAllScopesAreNonDestructive` | `gro` scopes remain on the non-destructive allowlist. |
| `TestGrwScopesCoverGroPerService` and `TestGrwScopesAreKnown` | A service touched by `grw` retains that service's `gro` scopes and adds only known scopes. |
| `TestGroNeverLinksWriteCode` | The `gro` link graph cannot include write packages. |
| `TestGrwLinksWriteCode` | The `grw` graph includes its required write packages. |
| `TestNoDestructiveAPIMethodsInProductionCode` | `gro` production dependencies contain no forbidden destructive calls. |
| `TestLdflagsStampTheLinkedVersionPackage` | Makefile version stamps target the linked version package. |

See [golden principles](golden-principles.md) for the coding rules around this structure.
