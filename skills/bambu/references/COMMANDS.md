# bambu command reference

Generated from `bambu schema`. Run `bambu <command> --help` for the authoritative, current flags.

## Global flags

| flag | help |
|---|---|
| `--json, -j` | JSON on stdout (NDJSON for `status --watch` and `monitor`). Also `BAMBU_JSON=1`. |
| `--plain, -p` | Tab-separated output, no color. |
| `--quiet, -q` | Only the primary value (state, path, PASS/FAIL). |
| `--no-color` | Disable colors (also `NO_COLOR`). |
| `--no-input` | Never prompt. |
| `--printer, -P` | Printer name (`BAMBU_PRINTER`; default: `default_printer`, or the only one). |
| `--config` | Config file (`BAMBU_CONFIG`; default `~/.config/bambu/config.toml`). |

## Commands

### `bambu auth remove <name>`

Delete a printer's access code from the keychain (requires --confirm).

| flag | type | default | help |
|---|---|---|---|
| `--confirm` | bool |  | Required. |

### `bambu auth set <name>`

Store a printer's LAN access code in the OS keychain (read from stdin).

| flag | type | default | help |
|---|---|---|---|
| `--no-check` | bool |  | Don't verify the code against the printer. |

### `bambu auth status`

Show where each printer's access code comes from; --check connects (read-only).

| flag | type | default | help |
|---|---|---|---|
| `--check` | bool |  | Connect to each printer (read-only) to verify the code. |

### `bambu camera snapshot`

Save one camera frame as JPEG (X1/H2/P2S series; needs ffmpeg and LAN Mode Liveview).

| flag | type | default | help |
|---|---|---|---|
| `--output, -o` | string |  | Output .jpg (default ./<printer>-<time>.jpg). |

### `bambu exit-codes`

Print the exit code table.

### `bambu filament load`

Unload the toolhead and load an AMS slot: a remote colour change at a pause (requires --confirm).

| flag | type | default | help |
|---|---|---|---|
| `--slot, -s` | string |  | AMS slot to load: 1-4 (first AMS) or A1-D4. (required) |
| `--confirm` | bool |  | Required: the printer cuts the filament in the toolhead, loads the slot and purges. Only as part of an approved job. |
| `--timeout` | time.Duration | 5m | How long to wait for the printer to report the slot loaded (exit 14 if it doesn't). |

### `bambu monitor`

Follow the current job until it ends; exit code reflects the outcome.

| flag | type | default | help |
|---|---|---|---|
| `--snapshot-at-layer` | int |  | Save one camera frame when this layer is reached (0 = off). |
| `--snapshot-dir` | string | . | Directory for snapshots. |
| `--exec` | string |  | Shell command run on events (snapshot, error, final) with BAMBU_* env vars. |
| `--timeout` | time.Duration |  | Give up after this long (exit 14 if the job is still active). 0 = no limit. |
| `--start-grace` | time.Duration | 120s | If no job is active, how long to wait for one to start. |

### `bambu preflight <file>`

Run the safety gates for a sliced file (read-only).

| flag | type | default | help |
|---|---|---|---|
| `--slot, -s` | []string |  | AMS slot: 1-4 (first AMS) or A1-D4. Once per filament, in filament order (--slot A4 --slot A1). (required) |
| `--filament-remaining` | []string |  | Grams left on a spool you checked, e.g. A2=50g, for this invocation only. Repeat per slot; sufficient estimates WARN (also with --strict), insufficient estimates FAIL. |
| `--no-ftp` | bool |  | Skip the FTPS login check. |

### `bambu print pause`

Pause the running job (requires --confirm).

| flag | type | default | help |
|---|---|---|---|
| `--confirm` | bool |  | Required: this acts on a real print. |

### `bambu print resume`

Resume a paused job (requires --confirm).

| flag | type | default | help |
|---|---|---|---|
| `--confirm` | bool |  | Required: only resume once the cause of the pause is fixed. |
| `--wait` | time.Duration | 30s | How long to wait for the printer to report RUNNING (exit 14 if it doesn't). |

### `bambu print send <file>`

Upload a sliced file and start it (requires --confirm and a passing preflight).

| flag | type | default | help |
|---|---|---|---|
| `--slot, -s` | []string |  | AMS slot: 1-4 (first AMS) or A1-D4. Once per filament, in filament order (--slot A4 --slot A1). (required) |
| `--filament-remaining` | []string |  | Grams left on a spool you checked, e.g. A2=50g, for this invocation only. Repeat per slot; sufficient estimates WARN (also with --strict), insufficient estimates FAIL. |
| `--confirm` | bool |  | Required to actually print. Only pass it after a human approved this exact file and confirmed the plate is clear. |
| `--dry-run, -n` | bool |  | Run preflight and show the exact upload path and MQTT payload; send nothing. |
| `--timelapse` | bool | config, else true | Record a timelapse. Explicit --timelapse=false is supported. |
| `--no-timelapse` | bool | false | Disable recording for this print. Cannot combine with --timelapse. |
| `--wait` | time.Duration | 180s | How long to wait for the job to start. |

### `bambu print stop`

Abort the running job, irreversibly (requires --confirm).

| flag | type | default | help |
|---|---|---|---|
| `--confirm` | bool |  | Required: stopping is irreversible. |

### `bambu printer add <name>`

Add or update a printer (idempotent).

| flag | type | default | help |
|---|---|---|---|
| `--host` | string |  | IP address or hostname. (required) |
| `--serial` | string |  | Serial number (printer Settings > Device, or bambu printer discover). (required) |
| `--model` | string | X1C | Model: X1C, X1, X1E, P1P, P1S, A1M, A1, P2S, A2L, X2D, H2D, H2DP, H2S, H2C. |
| `--nozzle` | float64 | 0.4 | Installed nozzle diameter (mm). |
| `--plate` | string | textured_plate | Installed build plate. |
| `--default` | bool |  | Make this the default printer. |

### `bambu printer default <name>`

Set the default printer.

### `bambu printer discover`

Listen for printers announcing themselves on the LAN (SSDP, UDP 2021).

| flag | type | default | help |
|---|---|---|---|
| `--timeout` | time.Duration | 10s | How long to listen (printers announce every few seconds). |

### `bambu printer list`

List configured printers.

### `bambu printer remove <name>`

Remove a printer from the config (requires --confirm).

| flag | type | default | help |
|---|---|---|---|
| `--confirm` | bool |  | Required. |

### `bambu recipe list`

List recipes (built-in and user).

### `bambu recipe show <name>`

Show one recipe.

### `bambu schema [command]`

Dump the command tree as JSON for agents.

### `bambu slice <model>...`

Slice separate models on one plate using Bambu Studio and a recipe. Studio arranges batches with at least 3 mm between objects. Stored orientation is kept unless --auto-orient is explicit.

| flag | type | default | help |
|---|---|---|---|
| `--recipe, -r` | string |  | Recipe name (see: bambu recipe list). (required) |
| `--filament, -f` | []string |  | Filament preset to use instead of the recipe's (e.g. "Generic PLA", "Bambu PLA Matte"). Repeat once per filament in project order. |
| `--color` | []string |  | Spool colour per --filament, same order (e.g. FFFFFF). Required with two or more filaments: Bambu Studio sizes the purge between them from the colours. |
| `--object-filament` | []int |  | One 1-based --filament index per input model, e.g. 1,1,2. Mutually exclusive with --filament-change-z. |
| `--filament-change-z` | []float64 |  | The next --filament starts on the first layer above Z mm (the top of the previous filament's last layer); the AMS swaps automatically. Once per filament after the first. |
| `--set, -s` | []string |  | Override a Bambu Studio setting: key=value (repeatable; comma-separated batches and JSON lists supported). |
| `--name, -n` | string |  | Output base name (default <model>-<recipe>). |
| `--out, -o` | string |  | Output directory (default: config output_dir, else current dir). |
| `--part-spacing` | float64 | 3 | Minimum spacing between objects in a batch, in mm (at least 3). |
| `--auto-orient` | bool |  | Let the slicer re-orient the model (default: keep the model's orientation). |
| `--slot` | string |  | Record the intended AMS slot in the summary; send still requires --slot. |
| `--strict` | bool |  | Require a plate preview and reject slicer warnings before publishing outputs. |

### `bambu slicer info`

Show the discovered Bambu Studio and whether the printer's presets resolve.

### `bambu status`

Printer status (read-only). --watch streams changes.

| flag | type | default | help |
|---|---|---|---|
| `--watch, -w` | bool |  | Stream changes (NDJSON with --json) until interrupted. |
| `--raw` | bool |  | Include the raw merged push_status object (--json only). |

### `bambu timelapse list`

List timelapse videos, newest first. Exit 3 if none.
JSON: printer and timelapses entries with name, bytes and UTC mtime.

### `bambu timelapse pull [<name>]`

Download one timelapse by name or --latest, using the configured access-code resolver.
Never overwrites local files or changes printer files. Without -o, saves ./<name>.

| flag | type | default | help |
|---|---|---|---|
| `--latest` | bool | | Pull the newest nonempty video (by mtime, then name). |
| `--output, -o` | string | | Output file, or an existing directory. Never overwrites. |

### `bambu version`

Print version information.

