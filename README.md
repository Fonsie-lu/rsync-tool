# rsynctool

A terminal UI for syncing a set of predefined directories to a remote host over `rsync` + SSH. Pick an entry, hit enter, type your SSH password once, and watch per-file and overall progress in a live log.

Built with [Bubble Tea v2](https://charm.land/bubbletea) (Bubble Tea, Bubbles, and Lip Gloss v2).

## Features

- Vim-style entry list with add / edit / delete, persisted to a JSON config.
- Sync a single entry or all entries in one queued run.
- Live progress: a per-file line (name, size, progress bar) that rewrites in place, plus an overall bar driven by rsync's `to-chk` counts.
- SSH password handed to `ssh` via a temporary `SSH_ASKPASS` helper — the password travels through the environment, never on the command line or in a file. Leave it blank to use key-based auth.
- Config auto-created on first run as a template you can edit.

## Requirements

- Go 1.26+ (to build)
- `rsync` and `ssh` on your `PATH`
- An SSH-reachable target host

## Install

```sh
go build -o rsynctool .
```

Then move the binary somewhere on your `PATH`, or run it in place with `./rsynctool`.

## Configuration

On first run, rsynctool writes a default `rsynctool.json` to the working directory and uses it as a template. On later runs it loads `rsynctool.json` from the working directory, falling back to `~/.config/rsynctool.json`. Saves go back to whichever file was loaded.

```json
{
  "rsync_path": "rsync",
  "source_root": "/home/fonsie",
  "target": "fonsie@192.168.0.23",
  "dest_root": "/home/fonsie",
  "entries": [
    { "source": "/doc/opencode/mediaplayer/mediaplayer", "target": "/tool/" }
  ]
}
```

| Field         | Meaning                                                             |
| ------------- | ------------------------------------------------------------------- |
| `rsync_path`  | rsync binary to invoke (defaults to `rsync`).                       |
| `source_root` | Local base path. Each entry's `source` is joined to this.           |
| `target`      | SSH target, `user@host`.                                            |
| `dest_root`   | Remote base path. Each entry's `target` is joined to this.          |
| `entries`     | List of `{source, target}` pairs to sync. At least one is required. |

For each entry, rsynctool runs:

```
rsync -a --progress <source_root>/<source> <target>:<dest_root>/<target>/
```

A `source` ending in `/` copies the directory's **contents** (rsync trailing-slash semantics); otherwise the named file or directory is copied as-is into the target.

## Usage

Run `rsynctool` in a directory holding (or where you want to create) `rsynctool.json`.

### Keys

| Key            | Action                                                      |
| -------------- | ----------------------------------------------------------- |
| `j` / `k`      | Move selection down / up                                    |
| `i`            | Add a new entry                                             |
| `e`            | Edit the selected entry                                     |
| `dd`           | Delete the selected entry (the last entry can't be deleted) |
| `enter`        | Sync the selected entry                                     |
| `a`            | Sync all entries                                            |
| `x`            | Cancel the running sync                                     |
| `q` / `ctrl+c` | Quit                                                        |

In the add/edit dialog, `tab` / `enter` move between fields, `enter` on the target field saves, and `esc` cancels. In the password dialog, `enter` starts the sync and `esc` cancels.
