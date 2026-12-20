# bambu — SPEC (v0.1)

`bambu` is a CLI for Bambu Lab printers in **LAN mode with Developer Mode enabled**. It slices headlessly with the
Bambu Studio CLI, runs safety checks, sends jobs, monitors them and grabs camera frames. It is meant for humans and
AI agents. This file is the build contract; README.md is the user-facing doc.

## 1. Scope

In v0.1:
- Multiple named printers in a TOML config.
- Access code stored in the OS keychain.
- Printer discovery over SSDP.
- Headless slicing (STL/3MF/OBJ) with Bambu Studio system presets, flattened by us, plus built-in and user recipes.
- Preflight safety gates.
- LAN send: implicit FTPS upload, read-back MD5, then the MQTT `project_file` command.
- Pause / resume / stop. `resume` succeeds only once the printer reports RUNNING.
- Multi-filament jobs with automatic AMS changes by object or layer height and one `--slot` per filament.
- `filament load`: a remote AMS colour change while paused (the manual route when the second colour isn't in the job).
- `ams set`: record a human-identified, non-RFID spool's metadata while idle, with verified read-back.
- Status, and a streaming `status --watch`.
- `monitor` with a layer-N snapshot and an exec hook.
- Camera snapshot for RTSPS models (X1/X1E/H2/P2S/X2D) via ffmpeg.
- Introspection: `schema`, `exit-codes`, `version`, `auth status`.

Out of scope for v0.1:
- Cloud API and Bambu Connect.
- Painting multiple colours onto a single object.
- The P1/A1 camera, which uses the port-6000 JPEG protocol: a clear error for now.
- Changing persistent printer settings other than AMS spool metadata: no xcam/AI toggles, network configuration, or direct temperature controls. The chamber light is an explicit, verified control.
- OrcaSlicer (see §8).

## 2. Settled decisions

| Topic | Decision | Why |
|---|---|---|
| Language/CLI | Go 1.25+, `alecthomas/kong` | same as voska/qbo-cli |
| Config | TOML at `$BAMBU_CONFIG`, else `$XDG_CONFIG_HOME/bambu/config.toml`, else `~/.config/bambu/config.toml` (macOS and Linux), `%AppData%\bambu\config.toml` (Windows) | `tobiasbischoff/bambu-cli` uses `~/.config/bambu/config.json`; we only ever read/write `config.toml`, so the two coexist |
| Secrets | `zalando/go-keyring`; service `bambu`, account `<serial>` | pure Go; on macOS it writes via `security -i` on stdin, so the secret is never in argv. Keyed by serial so renaming a printer keeps its code |
| Access code resolution | keychain → `BAMBU_ACCESS_CODE` → (macOS/Windows/Linux) Bambu Studio's `BambuStudio.conf` (`access_code`/`user_access_code` by serial), used only as a fallback | explicit, discoverable; source is reported by `auth status` |
| MQTT | `eclipse/paho.mqtt.golang` | stable, small |
| FTPS | small built-in implicit-TLS client (`internal/ftps`) | the printer requires TLS session reuse on data connections and implicit TLS on 990; STOR, RETR, NLST, SIZE, MDTM |
| Camera | shell out to `ffmpeg` (`-rtsp_transport tcp -tls_verify 0`) | ffmpeg ≥ 8 verifies TLS by default; the printer cert is self-signed |
| Slicer | Bambu Studio CLI, presets flattened by us (§8) | the CLI does not resolve `inherits`/`include` |
| Colors | `muesli/termenv`; honours `NO_COLOR` / `--no-color` | qbo-cli pattern |

## 3. Command tree

The tree is noun-verb where there is a real noun: `printer`, `auth`, `print`, `camera`, `recipe`, `slicer`, `ams`.
Top-level verbs are kept for the high-frequency, single-purpose actions an operator types all the time: `status`, `slice`, `preflight`, `monitor`.

```
bambu status [--watch]                       # read-only; --watch streams NDJSON until Ctrl-C
bambu slice <model>... --recipe R [--part-spacing 3] [--filament PRESET --color RRGGBB]... [--object-filament I,J,... | --filament-change-z Z] [--set k=v]... [--name N] [--out DIR] [--auto-orient]
bambu preflight <file.gcode.3mf> --slot S [--slot S2]... [--no-ftp]
bambu print send <file.gcode.3mf> --slot S [--slot S2]... (--dry-run | --confirm) [--timelapse | --no-timelapse] [--wait 180s]
bambu print pause|stop --confirm
bambu print resume --confirm [--wait 30s]     # exit 0 only once the printer reports RUNNING
bambu filament load --slot S --confirm [--timeout 5m]  # paused or idle; exit 0 only once S is in the toolhead
bambu ams set --slot S --type PLA --filament-id GFL99 --color RRGGBB --nozzle-temp-min T --nozzle-temp-max T (--dry-run | --confirm) [--wait 10s]
bambu monitor [--snapshot-at-layer N] [--snapshot-dir D] [--exec CMD] [--timeout 2h]
bambu camera snapshot [-o file.jpg]
bambu timelapse list
bambu timelapse pull [<name> | --latest] [-o file-or-existing-directory]
bambu printer add <name> --host H --serial S [--model X1C] [--nozzle 0.4] [--plate textured_plate] [--default]
bambu printer list | remove <name> --confirm | default <name> | discover [--timeout 10s]
bambu auth set <printer>           # access code from stdin (or TTY prompt)
bambu auth status [--check]        # per printer: source of the code; --check connects (read-only)
bambu auth remove <printer> --confirm
bambu recipe list | show <name>
bambu slicer info                  # discovered Bambu Studio binary/resources/version
bambu schema [command...]          # CLI tree as JSON
bambu exit-codes
bambu version
```

Global flags:
- `--json/-j` (env `BAMBU_JSON=1`), `--plain/-p`, `--quiet/-q`, `--no-color`, `--no-input`
- `--printer/-P NAME` (env `BAMBU_PRINTER`; otherwise the config default; otherwise the only printer)
- `--config PATH` (env `BAMBU_CONFIG`)

Slots: `1`–`4` (first AMS) or `A1`…`D4`, plus `ext` for the external spool (tray 254).
- tray id = ams_index × 4 + slot_index (A1 = 0).
- For the external spool, `use_ams` is false and `ams_mapping` is `[254]`. Documented, unverified.

## 4. Output contract

- **stdout is data and stderr is for humans.** `--json` prints one JSON object. `--watch`/`monitor` print NDJSON, one event per line.
- **`--plain`** prints TSV of a command's key fields.
- **`--quiet`** prints the primary value only:
  - status: state
  - slice: the path of the .gcode.3mf
  - snapshot: the path of the image
  - timelapse list: video basenames, one per line
  - timelapse pull: the absolute downloaded path
  - ams set: the normalized slot label
  - send: state
  - preflight: PASS/FAIL
- **Errors in `--json` mode** print `{"error":{"code":N,"name":"...","message":"...","hint":"..."}}` to stdout **and** a human line to stderr.
- **Field names** are snake_case and stable. This is an API contract under semver.

## 5. Exit codes

| code | name | meaning |
|---|---|---|
| 0 | success | |
| 1 | error | unexpected |
| 2 | usage | bad flags/args, unknown setting key |
| 3 | empty | nothing found (e.g. `printer discover` saw none, `printer list` empty) |
| 4 | auth_required | no access code, or MQTT/FTPS refused the code |
| 5 | not_found | file, printer name, preset or recipe not found |
| 6 | forbidden | printer rejected the command (Developer Mode off / signature required) |
| 8 | retryable | printer unreachable / timeout |
| 9 | gate_failed | preflight FAIL, missing `--confirm`, printer busy |
| 10 | config_error | bad/missing config, slicer not found |
| 11 | slice_failed | Bambu Studio returned non-zero (`return_code` in JSON) |
| 12 | print_failed | monitor: job ended FAILED |
| 13 | print_paused | monitor: job PAUSED (e.g. first-layer or spaghetti halt); needs a human |
| 14 | timeout | monitor `--timeout` reached while the job is still active |

## 6. Config

```toml
default_printer = "workshop"
output_dir = "."                 # where slice writes <name>.gcode.3mf/.png/.summary.json
recipes_dir = ""                 # extra recipes (*.json); default <config dir>/recipes

[slicer]
path = ""                        # Bambu Studio binary; env BAMBU_STUDIO_PATH wins
resources = ""                   # resources dir containing profiles/BBL.json (auto-detected)

[printers.workshop]
host = "192.168.1.50"
serial = "01S00A000000000"
model = "X1C"                    # alias → Bambu Studio printer_model (see internal/printer/models.go)
nozzle = 0.4
plate = "textured_plate"         # installed plate: textured_plate|cool_plate|eng_plate|hot_plate|supertack_plate
```

Precedence:
- Printer selection: `--printer` > `BAMBU_PRINTER` > `default_printer` > the single configured printer.
- Output dir: `--out` > `output_dir` > cwd.

## 7. Printer protocol (see docs/protocol.md)

**MQTT:**
- `mqtts://host:8883`, user `bblp`, password = access code, TLS without verification (the printer cert is self-signed).
- Subscribe to `device/<serial>/report`; publish to `device/<serial>/request`.
- `{"pushing":{"sequence_id":"0","command":"pushall"}}` returns the full status.
- Developer Mode is detected from `print.fun`: bit `0x20000000` set means signatures are required, so Developer Mode is off.

**FTPS:**
- Implicit TLS on port 990, user `bblp`. Sequence: `PBSZ 0`, `PROT P`, `TYPE I`, `PASV`.
- Data connections resume the control TLS session. Connect to the configured host, not the PASV IP.
- Upload to `/<name>.gcode.3mf`, then read it back (`RETR`) and compare MD5.
- Timelapses: `NLST /timelapse/`, then `SIZE` and `MDTM` for immediate `.mp4`/`.avi`
  entries (case insensitive, no hidden files or recursion). `MDTM` is interpreted
  as UTC per RFC 3659 and emitted as RFC 3339; X1C reports seconds, fractional
  seconds are preserved if provided. Sort by mtime descending, then name descending.
  Listing JSON is `{"printer":"name","timelapses":[{"name":"video.mp4","bytes":123,"mtime":"2026-01-02T03:04:05Z"}]}`.
  Empty is `timelapses:[]` with exit 3. An unavailable directory or invalid metadata
  is an error (exit 8), never an empty result.
- Pull requires exactly one basename or `--latest` (invalid selection exits 2;
  named file absent exits 5; a named zero-byte file exits 1; latest with no
  nonempty candidates exits 3). `--latest` skips zero-byte placeholders.
  Output defaults to the
  basename in cwd; `-o` is a file or existing directory, never stdout (`-`).
  Stream `RETR` into a same-directory private temp file. Require successful
  transfer completion, nonzero bytes matching the listed size, and unchanged
  `SIZE`/`MDTM` afterward. Changed or incomplete transfers exit 8 and remove the
  temp file. Flush and close before publishing with a non-overwriting hard link;
  existing destinations or local filesystem failures exit 1. Temp files are also
  removed on interruption. No remote writes or deletes are issued.
  Pull JSON is `{"printer":"name","name":"video.mp4","path":"/absolute/video.mp4","bytes":123,"mtime":"2026-01-02T03:04:05Z"}`;
  plain columns are printer, name, path, bytes, mtime. List plain columns are
  name, bytes, mtime. File integrity is verified by byte count and stable metadata;
  playback is not validated by the CLI.
  Downloads use a 60-second read idle timeout; context deadlines and cancellation
  still apply. Local write failures exit 1, separately from network failures (8).

**`project_file` payload** (verified against X1C firmware 01.12 on 2026-09-23 → `result: SUCCESS`, then RUNNING):

```json
{"print":{"sequence_id":"<n>","command":"project_file","param":"Metadata/plate_1.gcode",
 "url":"file:///sdcard/<name>.gcode.3mf","subtask_name":"<name>","md5":"<md5 of Metadata/plate_1.gcode>",
 "project_id":"0","profile_id":"0","task_id":"0","subtask_id":"0","bed_type":"auto",
 "timelapse":true,"bed_leveling":true,"flow_cali":true,"vibration_cali":true,"layer_inspect":true,
 "use_ams":true,"ams_mapping":[<tray id per project filament, -1 unused>]}}
```

**Control:** `{"print":{"sequence_id":"<n>","command":"pause"|"resume"|"stop","param":""}}` at QoS 1.

**Filament load** (Bambu Studio `command_ams_change_filament`; verified against X1C firmware 01.12 on 2026-10-08 during a
pause, A4 → A1): `{"print":{"sequence_id":"<n>","command":"ams_change_filament","ams_id":A,"slot_id":S,"target":A*4+S,
"curr_temp":<mid of loaded tray's range>,"tar_temp":<mid of target tray's range>}}` (210 when a tray has no range).
Done when `ams.tray_now` is the target and `ams_status >> 8` is no longer `0x01` (filament_change) nor the stage a
loading/unloading one.

**AMS metadata:** Studio's `command_ams_filament_settings` sends
`{"print":{"sequence_id":"<n>","command":"ams_filament_setting","ams_id":A,"slot_id":S,"tray_id":S,
"tray_info_idx":"<filament ID>","setting_id":"","tray_type":"PLA","tray_color":"RRGGBBFF",
"nozzle_temp_min":200,"nozzle_temp_max":230}}`. `tray_id` is local to the AMS (0–3).
All metadata fields are required; colors accept an optional `#`, and temperatures
must satisfy 150 ≤ min ≤ max ≤ 350 °C. Common Generic profile IDs (PLA, PETG, ABS,
ASA, PA, PC, TPU) are checked against the material type. For other IDs, the caller
must supply a matching pair; the CLI does not resolve slicer presets.
`tray_exist_bits` is a hexadecimal physical detection mask, independent of configured
`tray_type`. Refuse missing detection or an empty slot, RFID identity, active jobs
(including PAUSE), busy AMS operations, blocking errors, and missing Developer Mode.
After publishing, request fresh `pushall` reports and compare type, filament ID, full
RGBA color, and both temperature bounds. Exit 14 means submitted, unverified, with
before/after evidence in the error data. An identical initial report is a verified
no-op. Dry-run performs the same gates and returns `dry_run:true, sent:false,
verified:false` with the payload. Successful writes include `before`, `after`,
`sent`, `verified`, `payload`, and optional `ack` and calibration telemetry.
Plain columns: slot, type, filament_id, color, nozzle_temp_min, nozzle_temp_max,
dry_run, sent, verified. Bed/flow/speed remain slicing settings; tray calibration
is reported but never selected or changed by this command.

Status tray `present` is nullable physical detection from this mask; `loaded` retains
its existing meaning of nonempty material metadata. Preflight's `tray` gate fails
for an untyped tray even when present, naming `bambu ams set` as the recovery command.
Missing or malformed detection remains unknown, rather than evidence of an empty slot.

**Two-filament `ams_mapping`:** one entry per project filament in filament order, e.g. `[3, 0]` for A4 then A1
(Studio's "v0" format, `SelectMachine.cpp`). Not yet verified on a real print.

**HMS:**
- Code = `%04X_%04X_%04X_%04X` of attr>>16, attr&0xFFFF, code>>16, code&0xFFFF.
- Module = attr>>24; severity = code>>16 (1 fatal, 2 serious, 3 common, 4 info).
- Informational codes are an allowlist (`0C00_0300_0003_000B` "Inspecting first layer") plus severity `info`. `errors.blocking` is true when there is a `print_error` or any non-informational HMS code.

## 8. Slicing

Multiple inputs stay separate objects. Studio arranges with rotations disabled and
`--orient 0` unless explicitly requested. `--part-spacing` defaults to 3 mm and
must be finite and at least 3. Studio's CLI exposes spacing through sequential
object clearance, so a batch first exports an arrange-only project using that
clearance, then slices with the original machine/process presets, `--arrange 0`
and `--orient 0`. Temporary sequential settings never reach the sliced file.
A batch requiring multiple sliced plates fails before publishing. `model` in the
summary remains the first input; `models` lists all absolute input paths.

**Slicer discovery**, in order:
1. `BAMBU_STUDIO_PATH` / `slicer.path`
2. macOS: `/Applications/BambuStudio.app`, `~/Applications/BambuStudio.app`
3. Linux: `/usr/bin/bambu-studio`, `/opt/bambu-studio/bin/bambu-studio`, the Flatpak export (`/var/lib/flatpak/app/com.bambulab.BambuStudio/current/active/files/bin/bambu-studio`, same under `~/.local/share/flatpak`), and an extracted AppImage (`squashfs-root/AppRun`). A packed AppImage has no readable profiles: extract it (`--appimage-extract`), or set `slicer.resources`.
4. Windows: `%ProgramFiles%\Bambu Studio\bambu-studio.exe`

Resources are the first of `../Resources`, `../resources`, `../share/BambuStudio`, `./resources` (relative to the binary) that contains `profiles/BBL.json`.

**Preset flattening** mirrors `PresetBundle::load_vendor_configs_from_json`:
- Resolution order is resolved parent (`inherits`), then each `include` (minus name/type/from/setting_id), then own keys.
- Names are resolved via `BBL.json` `{machine,process,filament}_list` (nameless include templates are keyed by list name).
- Drop `inherits`, `include` and `instantiation`; set `from = "system"`.

**Recipe resolution:** recipes name presets **generically** (`"process": "0.20mm Standard"`, `"filament": "Bambu PLA Basic"`), and we pick the variant for the printer. Candidates are presets with the exact name or `name + " @…"`, with `instantiation` true, whose `compatible_printers` contains the machine preset (`<printer_model> <nozzle> nozzle`). Exact name wins, then the shortest. So `bambu` works for any model and nozzle Bambu ships presets for.

**Bed type:** `curr_bed_type` comes from the printer's configured plate unless the recipe or `--set` overrides it.

**`--set key=value`:**
- The key must exist in a flattened config (or be `curr_bed_type`), otherwise exit 2.
- Array settings broadcast a scalar to the existing length; a JSON array is accepted as-is.

**100% infill:** if `sparse_infill_density` is 100% and the pattern isn't in the solid-OK set, switch to `zig-zag` and add a note.

**Invocation:**
- Absolute `--outputdir` (a work dir under the user cache). Bambu Studio chdirs into its bundle, so relative paths break.
- `--slice 0 --arrange 1 --orient 0|1 --load-settings "m.json;p.json" --load-filaments f.json --export-3mf <name>.gcode.3mf <model>`
- Supports on and Studio returns -50 (nothing placed on the plate): Studio's arrange reserves a support margin around
  each part (24 mm tree, 6 mm normal), so a part that fills the plate is not placed. Run an arrange-only pass with
  `enable_support` off (`--arrange 1 ... --export-3mf placed.3mf <model>`), then slice `placed.3mf` with the original
  presets, `--arrange 0` and `--orient 0`, and add a note to the summary. Any other failure is reported as it is.
- Two or more filaments: `--load-filaments "f.json;f_2.json"`, `--filament-colour "#RRGGBB;#RRGGBB"` (Studio sizes the
  purge from the colours).
- `--object-filament=1,1,2` assigns 1-based preset indices in model order. Use at least two filaments, each at least
  once. Pass `--load-filament-ids`, `--allow-multicolor-oneplate` and colours during arrangement so Studio writes
  each object's `extruder`. Verify each object’s extrusion tool against `slice_info.config` and the requested
  colours and assignments before publishing. Exit 11 for unverifiable results. The slice summary's optional
  `object_filaments` follows `models`. The inspected job's `object_filaments` follows its plate `objects`.
- The mutually exclusive height mode uses `--load-custom-gcodes c.json` holding
  `{"mode":"MultiAsSingle","gcodes":[{"type":"ToolChange","print_z":<first layer top above Z>,"extruder":2,"color":"#RRGGBB","extra":""}]}`,
  the change the GUI's layer slider stores. Studio drops a ToolChange silently when the mode doesn't fit, so `slice`
  reads the `T<n>` changes back from the G-code and exits 11 (nothing in `<out>`) unless they match.
- Parse `result.json` (`return_code`, `error_string`, `sliced_plates`) and capture untimestamped stderr lines as `details`.

**Outputs:**
- `<out>/<name>.gcode.3mf`
- `<out>/<name>.png`: `Metadata/plate_1.png`, because `--export-png` can't be combined with `--slice`
- `<out>/<name>.summary.json`

**OrcaSlicer:** unsupported for now. 2.4.x CLI ignores `inherits` (#14718, fixed in #15438 after 2.4.2). Documented.

## 9. Recipes (embedded, `internal/recipe/recipes/*.json`; user recipes override by name)

All recipes use `brim_type = no_brim`. **Brims are opt-in** (`--set brim_type=outer_only --set brim_width=5`).

| name | process | filament | overrides |
|---|---|---|---|
| prototype-pla | 0.20mm Standard | Bambu PLA Basic | 2 walls, 15% gyroid |
| solid-pla | 0.20mm Standard | Generic PLA | 6 walls, inner wall 0.45, 100% zig-zag |
| functional-pla | 0.20mm Standard | Bambu PLA Basic | 6 walls, all widths 0.45, 100% zig-zag, 5 top/5 bottom, EFC 0.15 |
| functional-petg | 0.20mm Standard | Bambu PETG Basic | as functional-pla; nozzle 252 (both), textured-plate bed 70, fan max 30 (overhang fan left at preset 50) |

## 10. Preflight gates (FAIL blocks send; WARN informs)

`preflight` and `print send` accept `--strict`, retaining the Python operator's gates while keeping the existing Go
default: material variants must match exactly, temperature bounds must both be finite and valid, and unknown nozzle
material produces a WARN rather than an assumed match. `preflight.strict` records the selected mode. `slice --strict`
requires an extracted plate preview and rejects slicer warnings (including floating regions) with exit 11 before
publishing any new slice outputs. The JSON error includes the warning text and slicer log path. Without `--strict`,
warnings remain in the successful slice summary. All slices reject unexpected tool changes and stale
output from a previous invocation.

Both commands accept repeatable `--filament-remaining SLOT=AMOUNTg`, e.g. `A2=50g`,
for a spool checked by the operator when AMS telemetry is inaccurate. Amounts must
be finite nonnegative decimal grams with the `g` suffix, and slots must be mapped
by `--slot`; duplicate slots (including aliases) are usage errors (exit 2), checked
before connecting. The estimate applies only to the current invocation. It must
cover `used_g * 1.15 + 5`; insufficient estimates FAIL, sufficient estimates WARN
even with `--strict`. Other gates are unchanged. The amount gate's optional
`operator_estimate` JSON object records `stated_g`, `ams_remain_g`,
`ams_remain_pct`, and `required_g`; unknown AMS values remain null. Human detail
shows both sources, and confirmed sends also warn on stderr before uploading.

| gate | FAIL when | WARN when |
|---|---|---|
| printer_idle | gcode_state not IDLE/FINISH/FAILED | |
| no_errors | `errors.blocking` | |
| developer_mode | fun bit set / unknown | |
| sdcard | no SD card | |
| file_integrity | plate gcode md5 ≠ embedded .md5 | |
| sliced_for_printer | 3MF `printer_model` ≠ configured model | |
| single_filament | number of `--slot`s ≠ filaments in the plate | |
| nozzle_diameter | ≠ printer | |
| | | nozzle_type: material differs |
| bed_type | 3MF plate ≠ configured plate | |
| tray | slot empty, material unset, or type ≠ file type | filament_id differs (e.g. GFA01 vs GFA00) |
| filament_color | per-object jobs in strict mode if slot RGB is missing or differs | same condition without strict mode |
| filament_amount | remain_g < used_g × 1.15 + 5 | remaining unknown |
| nozzle_temp | outside filament range | |
| | tray to nozzle_temp run once per filament against its own slot; rows carry `"filament": N` on multi-filament jobs | |
| | | ai_protections: first_layer_inspector / spaghetti_detector / print_halt off |
| ftps_login | login + NLST failed | |

## 11. Package layout

```
cmd/bambu/main.go            entrypoint, version ldflags, error → exit code
internal/cmd/                kong command structs (Run(*Globals))
internal/config/             TOML config, printer selection
internal/auth/               keyring interface + access-code resolution (keyring/env/Studio conf)
internal/printer/            status model + summary, HMS, models table, MQTT client (interface Transport)
internal/ftps/               implicit-TLS FTPS client
internal/job/                3MF inspection, project_file payload, AMS mapping
internal/preflight/          gates
internal/slicer/             discovery, preset index/flatten, recipe resolution, invocation, result parsing
internal/recipe/             embedded + user recipes
internal/camera/             ffmpeg snapshot
internal/discover/           SSDP listener
internal/output/             modes, JSON/plain/human writers, colors
internal/errfmt/             exit codes, typed errors with hints
```

## 12. Safety rules (non-negotiable)

- `print send` requires `--confirm` and a PASS from preflight, re-run at send time. `--dry-run` never connects FTPS for writing and never publishes.
- `print pause|resume|stop` and `filament load` require `--confirm`. `filament load` runs only while PAUSE or
  IDLE/FINISH/FAILED. It refuses during a change, with a blocking HMS code, or on an empty slot. When paused, it also
  refuses without an AMS tray in the toolhead, or with a different material than the job's.
- `ams set` is the exception for human-identified, non-RFID spool metadata. It needs
  `--confirm`, an idle printer, physical filament detection, and fresh read-back;
  never use it to bypass a preflight mismatch. It does not load, heat, or select flow calibration.
- AI protections, network settings, and direct temperature controls stay read-only.
- The access code is never printed, never logged, and never written to config. `ffmpeg` errors are redacted.
- `--no-input` or a non-TTY stdin never prompts.

## 13. Milestones

1. Scaffold (Makefile, lint, CI, AGENTS.md), errfmt/output/config/auth.
2. Printer status + HMS + MQTT; `status`, `auth`, `printer`.
3. Slicer discovery + flatten + recipes + slice.
4. 3MF inspection + preflight + payload; `print send --dry-run`.
5. FTPS client; `print send`, control commands; `monitor`, `camera`.
6. Discovery, schema, docs, site, skill, release config.

### Recording defaults and X1C startup clearance

`print send` resolves timelapse as explicit `--timelapse` / `--no-timelapse`, then
`[print] timelapse`, then true. Giving both flags is a usage error. Config saves
preserve an explicit false; the MQTT `timelapse` field remains boolean.

`job.first_layer_clearance` reports verified status, object extrusion and collision
counts, the 1 mm margin, and an optional unverified reason. The parser follows
layer-1 `OBJECT_ID` markers, G90/G91 XY, M82/M83 E, G92 E resets and G0/G1/G2/G3
paths (relative I/J arc centres). Startup, travel, retractions and non-object
paths are excluded. X1C `start_line_clearance` fails intersections with X18–240,
Y0–12 or X0–18, Y0–28, expanded by 1 mm. Missing markers or unsupported object
arcs are NOT VERIFIED: WARN normally, FAIL in strict mode or send dry runs.
Other printer models do not acquire these X1C zones.
