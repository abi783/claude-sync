---
name: desktop-sync-setup
description: Set up claude-sync (this fork) to sync Claude Code sessions and the Claude desktop app sidebar across Macs. Use when the user says "set up claude-sync", "sync Claude desktop app across laptops", "sessions missing on my other Mac", "switched laptop", "install the claude-sync daemon", or asks to troubleshoot desktop session sync.
---

# Desktop app sync setup (claude-sync fork)

Full guide, read it before acting: `docs/desktop-sync-agent-guide.md` in the claude-sync repo (branch `feat/desktop-app-sync`, https://github.com/abi783/claude-sync). It covers verified app behavior, risks, troubleshooting and the acceptance test.

Facts to keep in mind:

- macOS only. The npm package is upstream and lacks `desktop` and `daemon`; build the fork: `go build -o ~/.local/bin/claude-sync ./cmd/claude-sync` (Go 1.24+).
- The desktop app reads its session index only at startup. After a sync, the user must quit (Cmd+Q) and reopen Claude to see new sessions. Tell them: "Switched laptop? Quit Claude (Cmd+Q) and reopen it."
- The app rewrites index files on load; one extra upload afterwards is normal.
- Unverified: app overwriting pulled index files, `.conflict` files in the app directory, wake-from-sleep pull, real launchd install. Say so to the user.

Runbook, one Mac at a time (never two first syncs at once):

1. Back up `~/.claude` and `~/Library/Application Support/Claude/claude-code-sessions`. Quit Claude desktop.
2. Build or install the fork binary; check `claude-sync desktop --help` works.
3. Bucket: Cloudflare R2 bucket plus an Object Read/Write API token (Account ID, Access Key ID, Secret Access Key, bucket name).
4. `claude-sync init` is interactive; run it where the user can see it. Provider r2, Passphrase encryption, same passphrase on every Mac (store it in a password manager), scope `sessions` recommended.
5. `claude-sync desktop enable`.
6. First Mac: `claude-sync push`. Other Macs: `claude-sync pull --dry-run`, then `claude-sync pull` (the first pull must be manual).
7. With the user's go-ahead: `claude-sync daemon install`, then `claude-sync daemon status` and `tail ~/.claude-sync/daemon.log`.
8. Run the two-Mac acceptance test from the guide.

Timing: push every 30s, pull every 2 min or on wake, so up to about 2.5 min plus an app restart.

Rollback: `claude-sync daemon uninstall`, `claude-sync desktop disable`, restore the backups.

Never touch the user's real directories without a backup, and do not run `claude-sync reset` or `init --force` without being asked.
