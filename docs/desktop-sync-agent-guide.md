# Desktop app sync: setup guide for agents and humans

This guide is for a Claude agent (or a person) setting up this fork of claude-sync on a non-technical user's Macs so that Claude Code sessions, including the ones shown in the Claude desktop app sidebar, follow the user from laptop to laptop. It is self-contained. Everything below was checked against the code, the two-machine E2E run, or the real desktop app on 2026-12-08, and anything not verified is listed under "Unverified risks".

## 1. What it does and does not do

Does:

- Syncs `~/.claude` (session transcripts under `projects/`, plans, tasks, `history.jsonl`, agents, skills, settings, and so on, depending on the sync scope chosen at `init`) through an encrypted bucket. Files are encrypted with age on the machine before upload.
- With `claude-sync desktop enable`, also syncs the desktop app's session index, `~/Library/Application Support/Claude/claude-code-sessions/<accountUUID>/<orgUUID>/local_*.json`, so sessions appear in the desktop sidebar on every machine. Absolute home paths inside those files (`cwd`, `originCwd`, and so on) are rewritten to each machine's own home directory.
- `claude-sync daemon install` runs a launchd agent that pushes every 30 seconds and pulls every 2 minutes or right after the Mac wakes from sleep.

Does not:

- Excludes `scheduled-tasks.json` and the `waiting-input/` directory from the desktop sync.
- Does not sync logins, MCP authentication, or anything else outside the paths above. The user signs in to Claude on each Mac themselves.
- Does not cover the phone app or claude.ai on the web.
- macOS only. Windows is not supported (`daemon install` prints a `schtasks` workaround only).
- Conflicts are last-writer-wins on the remote (see Troubleshooting).

## 2. Verified real-app behavior (real Mac, real Claude desktop app, 2026-12-08)

- The app reads the session index only at startup. An index entry added while the app is running does not show up until the app is quit (Cmd+Q) and reopened.
- On load the app rewrites each index file in its own format (it adds fields such as `titleSetAtMs` and `subagentsTruncatedFor`). This is normal. It causes one extra upload of each file after the first app launch.
- A copied index entry that points at an existing transcript (`cliSessionId`) was loaded and linked successfully.

Instruction to give the user: "Switched laptop? Quit Claude (Cmd+Q) and reopen it."

## 3. Unverified risks (tell the user, do not hide them)

- The app may overwrite a pulled index file for a session it has open in memory.
- Conflict copies named `<file>.conflict.<timestamp>` can appear in the app's `claude-code-sessions` directory. Whether the app ignores files that are not `local_*.json` is unknown.
- The wake-from-sleep pull trigger has not been tested on a real sleeping Mac.
- A real `daemon install` into launchd has not been tested. Only a fake `launchctl` in unit tests, and a plist that passes `plutil -lint`.
- The index file format is undocumented and may change with app updates. That is why the feature is opt-in.
- Worktree `cwd` values outside the user's home directory are not rewritten.
- launchd has no shell environment, so credentials that come from environment variables are not available to the daemon. Use the keys saved in `~/.claude-sync/config.yaml`.

## 4. How sync timing works

- Push: the daemon checks every 30 seconds. A file edited in the last 10 seconds is skipped until the next cycle (settle time). A half-written index JSON is never uploaded.
- Pull: every 2 minutes, and also on the first cycle after a wall-clock jump (wake from sleep).
- Worst case from "changed on Mac A" to "on disk on Mac B" is about 2.5 minutes. The desktop sidebar then needs an app restart on Mac B (section 2).
- A lock file `~/.claude-sync/sync.lock` keeps the daemon and manual commands from running together. If you run `push` or `pull` while the daemon is mid-cycle, it fails fast with "retry in a moment".

## 5. Setup runbook (agent operating on the user's Mac)

Do this on each Mac, one Mac at a time. Never run the first sync on two Macs at the same moment.

### 5.1 Prerequisites

- This fork is not published to npm; the npm package `@tawandotorg/claude-sync` is upstream and does not have the desktop or daemon commands. Build from the fork branch.
- Go 1.24 or newer (`go version`; `brew install go` if missing), and git.

```bash
git clone git@github.com:abi783/claude-sync.git
cd claude-sync
git checkout feat/desktop-app-sync
go build -o ~/.local/bin/claude-sync ./cmd/claude-sync   # or any directory on PATH
claude-sync --version
claude-sync desktop --help && claude-sync daemon --help  # confirm this is the fork build
```

(`make build` writes `bin/claude-sync` instead.) `daemon install` copies whichever binary you run to `~/.claude-sync/bin/claude-sync` and launchd runs that copy, so rebuild and rerun `daemon install` after updating.

### 5.2 Back up first (mandatory before the first pull)

```bash
STAMP=$(date +%Y%m%d-%H%M%S)
cp -R ~/.claude ~/claude-backup-$STAMP
cp -R "$HOME/Library/Application Support/Claude/claude-code-sessions" ~/claude-sessions-backup-$STAMP
```

Quit the Claude desktop app (Cmd+Q) before the first pull on a machine.

### 5.3 Bucket (once, on the first Mac)

Cloudflare R2 is recommended (free tier, S3-compatible). In the Cloudflare dashboard:

1. R2, create a bucket (for example `claude-sync`).
2. R2, Manage API tokens, create a token with Object Read and Write on that bucket.
3. Keep: the Account ID, the Access Key ID, the Secret Access Key, and the bucket name.

`claude-sync init` also supports s3, gcs, s3-compatible (Backblaze B2, MinIO, Wasabi) and webdav; see `claude-sync init --help`.

### 5.4 `claude-sync init` (interactive)

`init` is an interactive wizard (arrow keys and prompts). An agent cannot drive it through a plain non-interactive shell, so run it in a terminal the user can see, or have the user type the answers. Answer:

1. Provider: `r2`. Enter Account ID, Access Key ID, Secret Access Key, bucket name.
2. Encryption: choose Passphrase (not random key).
3. Passphrase: choose a strong one. Use the same passphrase on every Mac. Store it in the user's password manager before continuing. It is never saved on disk, and if it is lost the remote data cannot be decrypted (`claude-sync reset` starts over).
4. Scope: `full` or `sessions`. `sessions` syncs conversation data only and skips plugin caches; it is the safer choice for a non-technical user (`--scope sessions` does this non-interactively).
5. On the second and later Macs, enter the same bucket, keys, and the same passphrase. Init verifies the passphrase against the remote data ("Encryption key verified"). If you typed it wrong: `claude-sync init --passphrase`.

### 5.5 First Mac

```bash
claude-sync desktop enable
claude-sync push          # uploads ~/.claude and the desktop index; creates the sync state the daemon requires
claude-sync status        # should list no pending changes
```

### 5.6 Second and later Macs

Only after the first Mac's `push` has finished. Claude desktop must be quit (Cmd+Q) and the backups from 5.2 must exist.

```bash
claude-sync desktop enable
claude-sync pull --dry-run   # review what would be written
claude-sync pull             # the first pull must be manual; the daemon refuses to start without it
claude-sync status
```

Then open Claude desktop; the synced sessions should appear in the sidebar.

### 5.7 Install the background daemon (each Mac, after its first manual sync)

```bash
claude-sync daemon install
claude-sync daemon status
tail -n 20 ~/.claude-sync/daemon.log
```

`daemon install` copies the binary to `~/.claude-sync/bin/claude-sync`, writes `~/Library/LaunchAgents/com.claude-sync.daemon.plist`, starts it with launchctl, and removes the claude-sync `auto` SessionStart/Stop hooks from Claude Code settings (the daemon replaces them). Run it only with the user's go-ahead, since it changes their login items and settings.

### 5.8 Verify

- `daemon status` shows the agent loaded and recent log lines. The log shows "daemon started" and, after activity, lines like `main push: 2 uploaded`.
- `claude-sync status` shows no pending changes once the daemon has caught up.
- Do the acceptance test in section 8.

## 6. Safety rules for agents

- Back up `~/.claude` and the `claude-code-sessions` directory before the first pull on any Mac (5.2).
- Never run two Macs' first sync simultaneously. Finish Mac A (push), then do Mac B (pull).
- Quit the desktop app before the first pull.
- Do not edit or delete files in `~/.claude-sync/` by hand, other than the lock file in the lock-held case below.
- Do not run `claude-sync reset` or `init --force` without the user's say-so; they discard local configuration.
- Tell the user about the risks in section 3.

Uninstall and rollback:

```bash
claude-sync daemon uninstall    # stops and removes the launchd agent
claude-sync desktop disable     # push/pull/status stop including the desktop index
```

Then quit Claude desktop and restore from the backups if needed:

```bash
rm -rf ~/.claude && cp -R ~/claude-backup-<STAMP> ~/.claude
rm -rf "$HOME/Library/Application Support/Claude/claude-code-sessions" && \
  cp -R ~/claude-sessions-backup-<STAMP> "$HOME/Library/Application Support/Claude/claude-code-sessions"
```

(Check the backup exists and is complete before running the `rm`. Removing the remote bucket data is a separate step done in the Cloudflare dashboard.) The `auto` hooks removed by `daemon install` can be restored with `claude-sync auto enable` (see `claude-sync auto --help`).

## 7. Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `another claude-sync (daemon or CLI) is syncing, retry in a moment` | The lock `~/.claude-sync/sync.lock` is held, normally by the daemon mid-cycle. Wait a few seconds and retry. A lock whose process is dead, or older than 10 minutes, is taken over automatically. |
| A session is not in the desktop sidebar | The app reads the index only at startup. Quit (Cmd+Q) and reopen Claude. If still missing: `claude-sync status`, `claude-sync pull`, check `~/.claude-sync/daemon.log`, and confirm `claude-sync desktop enable` was run on that Mac and the file exists under `claude-code-sessions/<account>/<org>/`. Sessions are filed by account and org UUID, so the user should be signed in to the same Claude account on both Macs (not tested with different accounts). |
| `<file>.conflict.<timestamp>` files | Both machines changed the same file. The local version is kept and the remote copy is saved as the `.conflict` file. List them with `claude-sync conflicts --list`; resolve with `claude-sync conflicts` (interactive), or `--keep local` / `--keep remote` for all. The conflict copies are not synced. Whether the desktop app ignores a `.conflict` file inside its own directory is unverified, so resolve them promptly. |
| `/resume` or history looks incomplete | `history.jsonl` is union-merged on pull. If entries are still missing: `claude-sync rebuild-history` (rebuilds from the session files; keeps `history.jsonl.bak`). |
| Sessions do not appear for a project because folder paths differ | Home directories are mapped automatically. For other layouts, set the same token on both Macs in `~/.claude-sync/config.yaml`: `path_map:` with `~/work: WORK` on one and `~/Projects: WORK` on the other. |
| Daemon not running | `claude-sync daemon status`. If "Daemon not loaded", run `claude-sync daemon install`. If the log says `refusing to start: ... has no sync state`, do the manual `pull` (or `push` on the first Mac) first. |
| Log says `desktop sessions dir unavailable` | The `claude-code-sessions` directory does not exist on this Mac yet (the app has never created sessions here, or has not been opened). It is logged once per outage; nothing is deleted remotely. Open Claude desktop and start a Code session once so the app creates it; if it still reports unavailable, pull a session from the other Mac. |
| Wrong passphrase on a new Mac | `claude-sync init --passphrase`. |
| Credentials missing when run by the daemon | launchd has no shell environment; put credentials in `~/.claude-sync/config.yaml` via `init`, not in environment variables. |

## 8. Two-Mac acceptance test (Mac A and Mac B)

Run with the daemon installed on both, desktop sync enabled on both, and the same Claude login on both.

1. Quit Claude desktop on A and B. Start a Claude Code session on A in a folder under the home directory, send one message. Wait about 1 minute. `claude-sync status` on A shows nothing pending.
2. Wait up to 3 minutes. On B: the transcript exists under `~/.claude/projects/` in B's own encoded path (no A username in it: `grep -r "/Users/<A-username>" ~/.claude/projects` returns nothing, if the usernames differ).
3. On B, open Claude desktop. The session is in the sidebar and opens; resume it. (If it was already open, Cmd+Q and reopen.)
4. On B, add a message to that session and rename its title. Wait up to 3 minutes. On A, quit and reopen the app: the new message and title are there.
5. Edit `~/.claude/CLAUDE.md` on A. Within about 3 minutes it is on B, and `claude-sync status` is clean on both.
6. Check `~/.claude/history.jsonl` on both: both contain the prompts from steps 1 and 4.
7. Check that no `scheduled-tasks.json` or `waiting-input` content was transferred to B.
8. Close the lid on B for a few minutes, edit something on A, wake B. Note whether B catches up within about 2 minutes (the wake trigger is untested; report the result).
9. Edit the same file on A and B within the same minute. Confirm a `.conflict` file appears on one machine, `claude-sync conflicts --list` shows it, and nothing crashes.
10. `claude-sync daemon status` on both: loaded, log has no repeating errors.

If a step fails, see section 7 and report the exact log lines from `~/.claude-sync/daemon.log`.
