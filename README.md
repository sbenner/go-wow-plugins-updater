# WoW Retail Addon Updater

A Go CLI for updating World of Warcraft Retail addons through the official [CurseForge REST API](https://docs.curseforge.com/rest-api/). It runs on macOS and Linux and requires Go 1.24 or newer and a CurseForge API key.

| Addon | CurseForge project ID |
| --- | ---: |
| [Bartender4](https://www.curseforge.com/wow/addons/bartender4) | 13501 |
| [Deadly Boss Mods (Core)](https://www.curseforge.com/wow/addons/deadly-boss-mods) | 3358 |
| [Deadly Boss Mods (Dungeons)](https://www.curseforge.com/wow/addons/deadly-boss-mods-dbm-dungeons) | 314994 |
| [Titan Panel](https://www.curseforge.com/wow/addons/titan-panel) | 489 |
| [Details! Damage Meter](https://www.curseforge.com/wow/addons/details) | 61284 |

## Build and preview

```sh
go test ./...
go build -o go-wow-plugins-updater .
./go-wow-plugins-updater --help
./go-wow-plugins-updater --dry-run
```

The preview makes API requests for release metadata. It skips archive downloads and filesystem writes. The default destination in `config.yaml` is 
`/Applications/World of Warcraft/_retail_/Interface/AddOns/`. For a test installation, copy `config.yaml` into a separate directory, create a scratch AddOns directory, and set `addons_dir` in the copy. Relative directories resolve from the configuration file's location.

After reviewing the preview, close WoW and any addon managers before running an update.

```sh
./go-wow-plugins-updater --config config.yaml
```

## How updates work

- The CLI selects the newest available CurseForge release marked stable and compatible with the Retail flavor (type ID 517). It uses the upload time and breaks ties by file ID. Compatibility is determined at the flavor level.
- The CLI verifies archive length and the CurseForge checksum (SHA-1 when present, otherwise MD5). A missing or mismatched checksum, or an unavailable official download URL, stops the update.
- The CLI extracts each ZIP into a private staging directory. It rejects unsafe paths, symlinks, exceptional file types, case conflicts, and oversized archives. Installable top-level folders must contain a matching WoW TOC.
- Existing folders with matching names and TOCs can be adopted on the first update. The CLI replaces only the incoming addon's folders and rejects folders recorded for another project. Folders dropped from newer releases are left in place. WoW settings in `WTF/**/SavedVariables` stay outside the update.
- `addons.lock.json` lives alongside the YAML file and records the installation directory, display versions, file IDs, and addon folders. The CLI skips a matching file ID when the recorded folders still have matching TOCs. Use a separate config directory for each WoW installation.
- Each addon is committed independently. If a folder move or the lock write fails, the CLI attempts to restore that addon's previous folders. Earlier successful updates stay installed. If rollback fails or the process is forcibly terminated mid-update, inspect the hidden `.wow-update-*` staging directory in AddOns for backups before retrying.
