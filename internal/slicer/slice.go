package slicer

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/voska/bambu/internal/errfmt"
	"github.com/voska/bambu/internal/job"
	"github.com/voska/bambu/internal/recipe"
)

// SolidOKPatterns are sparse_infill_pattern values the slicer accepts at 100% density (valid top-surface
// patterns, per PrintConfig.cpp validation). Others fail with -18 "... doesn't work at 100% density".
var SolidOKPatterns = map[string]bool{
	"concentric": true, "zig-zag": true, "monotonic": true, "monotonicline": true, "globalmonotonicline": true,
	"alignedrectilinear": true, "hilbertcurve": true, "archimedeanchords": true, "octagramspiral": true,
}

// CLIErrors describes Bambu Studio CLI return codes (src/libslic3r/Utils.hpp). The shell sees 256+code.
var CLIErrors = map[int]string{
	-1: "generic error", -2: "invalid parameters", -3: "input file not found", -4: "invalid 3MF",
	-5: "config file error (bad preset JSON)", -6: "model file can not be parsed (supported: STL, 3MF, OBJ, AMF)",
	-7: "unsupported 3MF version", -13: "failed exporting 3MF", -17: "process not compatible with printer",
	-18: "invalid setting value(s)", -24: "3MF too new for this Bambu Studio",
	-50: "no suitable objects on plate (outside the plate or too big?)", -51: "validation error (object outside printable area?)",
	-100: "slicing error", -101: "G-code path conflicts",
}

// Request is one slice job.
type Request struct {
	Models          []string
	PartSpacingMM   float64
	Recipe          recipe.Recipe
	MachinePreset   string    // e.g. "Bambu Lab X1 Carbon 0.4 nozzle"
	Plate           string    // installed plate id, e.g. "textured_plate"
	Filaments       []string  // filament presets in project order (default: the recipe's)
	Colors          []string  // spool colour per filament (RRGGBB); Studio sizes the purge between filaments from them
	ObjectFilaments []int     // 1-based filament index per input model
	ChangeZs        []float64 // filament n+1 starts on the first layer above ChangeZs[n-1]
	Sets            []string  // key=value overrides
	Name            string    // output base name
	OutDir          string    // where the .gcode.3mf/.png/.summary.json go
	WorkDir         string    // scratch dir for configs and slicer output
	AutoOrient      bool
	StepPython      string // interpreter with CadQuery for STEP input (default python3)
	SuggestedSlot   string
	Strict          bool // require a preview and reject slicer warnings before publishing outputs
}

// Summary is the slice result (the --json contract).
type Summary struct {
	Name            string               `json:"name"`
	Recipe          string               `json:"recipe"`
	Description     string               `json:"recipe_description"`
	Model           string               `json:"model"`
	Models          []string             `json:"models"`
	PartSpacingMM   float64              `json:"part_spacing_mm,omitempty"`
	Gcode3MF        string               `json:"gcode_3mf"`
	PreviewPNG      string               `json:"preview_png"`
	SummaryJSON     string               `json:"summary_json"`
	TimeS           int                  `json:"time_s"`
	Time            string               `json:"time"`
	WeightG         float64              `json:"weight_g"`
	Layers          int                  `json:"layers"`
	Filaments       []job.Filament       `json:"filaments"`
	ObjectFilaments []int                `json:"object_filaments,omitempty"`
	FilamentChanges []job.FilamentChange `json:"filament_changes"`
	PrimeTower      bool                 `json:"prime_tower"`
	FilamentPresets []string             `json:"filament_presets"`
	BedType         string               `json:"bed_type"`
	BedTemp         string               `json:"bed_temp"`
	NozzleTemp      string               `json:"nozzle_temp"`
	NozzleFirst     string               `json:"nozzle_temp_initial"`
	Presets         map[string]string    `json:"presets"`
	Overrides       map[string]any       `json:"overrides"`
	Notes           []string             `json:"notes"`
	Warnings        []string             `json:"warnings"`
	Settings        map[string]any       `json:"settings"`
	AutoOrient      bool                 `json:"auto_orient"`
	SlicerLog       string               `json:"slicer_log"`
	StudioVersion   string               `json:"studio_version,omitempty"`
	SuggestedSlot   string               `json:"suggested_slot,omitempty"`
	Objects         []Object             `json:"objects"`
}

// Object reports the slicer's dimensions, including brim, for one plate object.
type Object struct {
	Name      string     `json:"name"`
	Footprint [3]float64 `json:"footprint_incl_brim_mm"`
}

// Configs are the flattened configs handed to the CLI.
type Configs struct {
	Machine, Process map[string]any
	Filaments        []map[string]any // one per filament, in project order
	Presets          map[string]string
	FilamentPresets  []string
	Applied          map[string]any
	Notes            []string
}

// Build resolves presets for the target machine and applies recipe + --set overrides.
func Build(ix *Index, req Request) (*Configs, error) {
	machine, err := ix.Flatten(KindMachine, req.MachinePreset)
	if err != nil {
		return nil, err
	}
	procName, err := ix.Find(KindProcess, req.Recipe.Process, req.MachinePreset)
	if err != nil {
		return nil, err
	}
	process, err := ix.Flatten(KindProcess, procName)
	if err != nil {
		return nil, err
	}
	bases := req.presets()
	c := &Configs{Machine: machine, Process: process, Applied: map[string]any{}, Notes: []string{}}
	for _, base := range bases {
		name, err := ix.Find(KindFilament, base, req.MachinePreset)
		if err != nil {
			return nil, err
		}
		f, err := ix.Flatten(KindFilament, name)
		if err != nil {
			return nil, err
		}
		c.Filaments = append(c.Filaments, f)
		c.FilamentPresets = append(c.FilamentPresets, name)
	}
	filament := c.Filaments[0]
	c.Presets = map[string]string{"machine": req.MachinePreset, "process": procName, "filament": c.FilamentPresets[0]}
	if bed, ok := bedName(req.Plate); ok {
		process["curr_bed_type"] = bed
	}
	// filament overrides and filament --set keys apply to every filament
	apply := func(targets []map[string]any, overrides map[string]any) {
		keys := make([]string, 0, len(overrides))
		for k := range overrides {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			for _, target := range targets {
				target[k] = coerce(target[k], overrides[k])
			}
			c.Applied[k] = targets[0][k]
		}
	}
	apply([]map[string]any{process}, req.Recipe.ProcessOverrides)
	apply(c.Filaments, req.Recipe.FilamentOverrides)
	for _, s := range splitSets(req.Sets) {
		k, v, ok := strings.Cut(s, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" {
			return nil, errfmt.New(errfmt.ExitUsage, "bad --set %q", s).WithHint("use --set key=value, e.g. --set wall_loops=4")
		}
		var targets []map[string]any
		switch {
		case has(filament, k):
			targets = c.Filaments
		case has(machine, k):
			targets = []map[string]any{machine}
		case has(process, k) || k == "curr_bed_type":
			targets = []map[string]any{process}
		case k == "nozzle_volume_type":
			// Stock machine presets omit this printer option; Run also passes it as
			// --nozzle-volume-type, without which Studio slices for a Standard nozzle.
			machine[k] = []any{}
			targets = []map[string]any{machine}
		default:
			return nil, errfmt.New(errfmt.ExitUsage, "unknown setting %q", k).
				WithHint("use a Bambu Studio config key (e.g. wall_loops, sparse_infill_density, brim_type); nothing was sliced")
		}
		var val any = v
		if strings.HasPrefix(v, "[") {
			var arr []any
			if json.Unmarshal([]byte(v), &arr) == nil {
				val = arr
			}
		}
		for _, target := range targets {
			target[k] = coerce(target[k], val)
		}
		c.Applied[k] = targets[0][k]
	}
	if _, ok := plateID(str(process["curr_bed_type"])); !ok {
		return nil, errfmt.New(errfmt.ExitUsage, "unsupported curr_bed_type %q", str(process["curr_bed_type"])).
			WithHint("one of: Textured PEI Plate, Cool Plate, Engineering Plate, High Temp Plate, Supertack Plate")
	}
	if strings.TrimSuffix(strings.TrimSpace(str(process["sparse_infill_density"])), "%") == "100" {
		if pat := str(process["sparse_infill_pattern"]); !SolidOKPatterns[pat] {
			c.Notes = append(c.Notes, fmt.Sprintf("sparse_infill_pattern %s is invalid at 100%% density; switched to zig-zag", pat))
			process["sparse_infill_pattern"] = "zig-zag"
			c.Applied["sparse_infill_pattern"] = "zig-zag"
		}
	}
	return c, nil
}

func has(m map[string]any, k string) bool { _, ok := m[k]; return ok }

// coerce shapes an override like the existing value: per-extruder-variant settings are string arrays,
// so a scalar is broadcast to the existing length; everything is stringified as the CLI expects.
func coerce(existing, v any) any {
	if arr, ok := v.([]any); ok {
		out := make([]any, len(arr))
		for i, x := range arr {
			out[i] = str(x)
		}
		return out
	}
	if ex, ok := existing.([]any); ok {
		n := len(ex)
		if n == 0 {
			n = 1
		}
		out := make([]any, n)
		for i := range out {
			out[i] = str(v)
		}
		return out
	}
	return str(v)
}

func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return ""
	case float64:
		return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%f", t), "0"), ".")
	}
	return fmt.Sprint(v)
}

func bedName(plate string) (string, bool) {
	for name, id := range job.BedTypes {
		if id == plate {
			return name, true
		}
	}
	return "", false
}

func plateID(bed string) (string, bool) {
	id, ok := job.BedTypes[bed]
	return id, ok
}

// NextLayerTop is the top of the first layer above z, which must itself be a layer top (first layer, then a fixed layer
// height). That is the print_z Bambu Studio stores for a filament change on that layer (IMSlider::add_code_as_tick): the
// first layer printed with the new filament.
func NextLayerTop(process map[string]any, z float64) (float64, error) {
	first, err1 := strconv.ParseFloat(str(process["initial_layer_print_height"]), 64)
	h, err2 := strconv.ParseFloat(str(process["layer_height"]), 64)
	if err1 != nil || err2 != nil || first <= 0 || h <= 0 {
		return 0, errfmt.New(errfmt.ExitConfig, "process preset has no usable initial_layer_print_height/layer_height (%v/%v)",
			process["initial_layer_print_height"], process["layer_height"]).WithHint("check the recipe's process preset")
	}
	if z < first-1e-6 {
		return 0, errfmt.New(errfmt.ExitUsage, "--filament-change-z %g is below the first layer top (%g mm)", z, first).
			WithHint("give the Z where the previous filament ends: the top of its last layer")
	}
	n := (z - first) / h
	if math.Abs(n-math.Round(n))*h > 1e-3 {
		return 0, errfmt.New(errfmt.ExitUsage, "--filament-change-z %g is not a layer top (%g mm first layer, then %g mm): use %g or %g",
			z, first, h, round3(first+math.Floor(n)*h), round3(first+math.Ceil(n)*h)).
			WithHint("the change happens between layers; give the top of the previous filament's last layer")
	}
	return round3(first + (math.Round(n)+1)*h), nil
}

func round3(f float64) float64 { return math.Round(f*1000) / 1000 }

var hexColor = regexp.MustCompile(`^[0-9A-Fa-f]{6}$`)

// presets are the filament presets in project order: the non-empty --filament values, else the recipe's.
func (req Request) presets() []string {
	var out []string
	for _, f := range req.Filaments {
		if strings.TrimSpace(f) != "" {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return []string{req.Recipe.Filament}
	}
	return out
}

// checkFilaments validates the multi-filament part of a request before anything is sliced.
func checkFilaments(req Request) ([]string, error) {
	n := len(req.presets())
	if ids := req.ObjectFilaments; ids != nil {
		if len(req.ChangeZs) > 0 {
			return nil, errfmt.New(errfmt.ExitUsage, "--object-filament and --filament-change-z cannot be combined")
		}
		if n < 2 || len(ids) != len(req.Models) {
			return nil, errfmt.New(errfmt.ExitUsage, "--object-filament needs at least two filaments and one index per model (%d models, %d indices)", len(req.Models), len(ids))
		}
		used := make([]bool, n)
		for i, id := range ids {
			if id < 1 || id > n {
				return nil, errfmt.New(errfmt.ExitUsage, "--object-filament for model %d must be in 1..%d, got %d", i+1, n, id)
			}
			used[id-1] = true
		}
		if i := slices.Index(used, false); i >= 0 {
			return nil, errfmt.New(errfmt.ExitUsage, "--object-filament does not use filament %d", i+1).WithHint("assign each filament or remove unused --filament and --color pairs")
		}
	} else if len(req.ChangeZs) != n-1 {
		return nil, errfmt.New(errfmt.ExitUsage, "%d filament(s) need %d --filament-change-z, got %d", n, n-1, len(req.ChangeZs)).
			WithHint("pass one --filament per filament in print order, and one --filament-change-z per filament after the first")
	}
	for i := 1; i < len(req.ChangeZs); i++ {
		if req.ChangeZs[i] <= req.ChangeZs[i-1] {
			return nil, errfmt.New(errfmt.ExitUsage, "--filament-change-z heights must be ascending, got %v", req.ChangeZs).
				WithHint("filament n+1 starts above the nth height")
		}
	}
	if (n > 1 || len(req.Colors) > 0) && len(req.Colors) != n {
		return nil, errfmt.New(errfmt.ExitUsage, "%d filament(s) need %d --color, got %d", n, n, len(req.Colors)).
			WithHint("pass each spool's colour in filament order (bambu status shows them); Bambu Studio sizes the purge between filaments from the colours")
	}
	colors := make([]string, 0, len(req.Colors))
	for _, c := range req.Colors {
		h := strings.TrimPrefix(strings.TrimSpace(c), "#")
		if !hexColor.MatchString(h) {
			return nil, errfmt.New(errfmt.ExitUsage, "bad --color %q", c).WithHint("use the spool's colour as RRGGBB hex, e.g. --color FFFF00")
		}
		colors = append(colors, "#"+strings.ToUpper(h))
	}
	return colors, nil
}

var safeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// SafeName turns a name into a file-safe base name.
func SafeName(s string) string { return strings.Trim(safeName.ReplaceAllString(s, "-"), "-.") }

type result struct {
	ReturnCode   int    `json:"return_code"`
	ErrorString  string `json:"error_string"`
	SlicedPlates []struct {
		WarningMessage string `json:"warning_message"`
		Filaments      []struct {
			ID         int      `json:"id"`
			MainUsedG  *float64 `json:"main_used_g"`  // model + support
			TotalUsedG *float64 `json:"total_used_g"` // adds purge and prime tower
		} `json:"filaments"`
		FeatureTypeTimes map[string]float64 `json:"feature_type_times"`
		Objects          []struct {
			Name string                                  `json:"name"`
			BBox *struct{ Width, Depth, Height float64 } `json:"bbox"`
		} `json:"objects"`
	} `json:"sliced_plates"`
}

// Run slices req with st and writes outputs into req.OutDir.
func Run(ctx context.Context, st *Studio, ix *Index, req Request) (*Summary, error) {
	models := req.Models
	if req.PartSpacingMM == 0 {
		req.PartSpacingMM = 3
	}
	if req.PartSpacingMM < 3 || math.IsNaN(req.PartSpacingMM) || math.IsInf(req.PartSpacingMM, 0) {
		return nil, errfmt.New(errfmt.ExitUsage, "--part-spacing must be finite and at least 3 mm")
	}
	models = append([]string(nil), models...)
	for i, path := range models {
		ext := strings.ToLower(filepath.Ext(path))
		switch ext {
		case ".stl", ".3mf", ".obj", ".amf", ".step", ".stp":
		default:
			return nil, errfmt.New(errfmt.ExitUsage, "unsupported model type %q", ext).WithHint("use .stl, .3mf, .obj, .amf or .step/.stp")
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, errfmt.Wrap(errfmt.ExitUsage, err, "resolve model path")
		}
		info, err := os.Stat(abs)
		if err != nil || info.IsDir() {
			return nil, errfmt.New(errfmt.ExitNotFound, "model not found: %s", path)
		}
		models[i] = abs
	}
	model := models[0]
	colors, err := checkFilaments(req)
	if err != nil {
		return nil, err
	}
	cfgs, err := Build(ix, req)
	if err != nil {
		return nil, err
	}
	tops := make([]float64, 0, len(req.ChangeZs))
	for _, z := range req.ChangeZs {
		top, err := NextLayerTop(cfgs.Process, z)
		if err != nil {
			return nil, err
		}
		tops = append(tops, top)
	}
	// Absolute paths everywhere: the Bambu Studio CLI chdirs into its app bundle (macOS: Contents/Resources),
	// so relative --outputdir/--export-3mf paths land inside the bundle or fail with -13.
	work, err := filepath.Abs(req.WorkDir)
	if err != nil {
		return nil, errfmt.Wrap(errfmt.ExitConfig, err, "work dir")
	}
	out, err := filepath.Abs(req.OutDir)
	if err != nil {
		return nil, errfmt.Wrap(errfmt.ExitConfig, err, "output dir")
	}
	for _, d := range []string{work, out} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return nil, errfmt.Wrap(errfmt.ExitConfig, err, "create %s", d)
		}
	}
	configs := map[string]map[string]any{"machine": cfgs.Machine, "process": cfgs.Process, "filament": cfgs.Filaments[0]}
	filKinds := []string{"filament"}
	for i, f := range cfgs.Filaments[1:] {
		kind := fmt.Sprintf("filament_%d", i+2)
		configs[kind] = f
		filKinds = append(filKinds, kind)
	}
	paths := map[string]string{}
	for kind, data := range configs {
		b, _ := json.MarshalIndent(data, "", " ")
		paths[kind] = filepath.Join(work, kind+".json")
		if err := os.WriteFile(paths[kind], b, 0o600); err != nil {
			return nil, errfmt.Wrap(errfmt.ExitConfig, err, "write %s config", kind)
		}
	}
	filPaths := make([]string, len(filKinds))
	for i, k := range filKinds {
		filPaths[i] = paths[k]
	}
	name := SafeName(req.Name)
	threemf := name + ".gcode.3mf"
	for _, stale := range []string{"result.json", "plate_1.gcode", threemf} {
		if err := os.Remove(filepath.Join(work, stale)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, errfmt.Wrap(errfmt.ExitConfig, err, "remove stale slicer output %s", stale)
		}
	}
	sources := append([]string(nil), models...)
	for i, path := range sources {
		ext := strings.ToLower(filepath.Ext(path))
		if ext == ".step" || ext == ".stp" {
			stepWork := filepath.Join(work, fmt.Sprintf("input-%d", i+1))
			if err := os.MkdirAll(stepWork, 0o750); err != nil {
				return nil, errfmt.Wrap(errfmt.ExitConfig, err, "create STEP work dir")
			}
			sources[i], err = prepareSTEP(ctx, req.StepPython, path, stepWork)
			if err != nil {
				return nil, err
			}
		}
	}
	// Studio reports basenames, including step-input.stl for every converted STEP.
	// Keep repeats of one file together but distinguish different files with the same name.
	if len(req.ObjectFilaments) > 0 {
		seen := map[string]string{}
		for i, src := range sources {
			base := filepath.Base(src)
			if prev, ok := seen[base]; ok && prev != src {
				alias, err := copyModel(src, work)
				if err != nil {
					return nil, err
				}
				defer func() { _ = os.Remove(alias) }()
				sources[i] = alias
			}
			seen[filepath.Base(sources[i])] = sources[i]
		}
	}
	modelSources := sources
	arrange := "1"
	if len(models) > 1 {
		src, err := arrangeModels(ctx, st, req, cfgs, paths, filPaths, colors, sources, work)
		if err != nil {
			return nil, err
		}
		sources = []string{src}
		arrange = "0"
	}
	orient := "0"
	if req.AutoOrient && len(models) == 1 {
		orient = "1"
	}
	args := []string{
		"--slice", "0", "--arrange", arrange, "--orient", orient, "--allow-rotations=0", "--avoid-extrusion-cali-region",
		"--load-settings", paths["machine"] + ";" + paths["process"], "--load-filaments", strings.Join(filPaths, ";"),
	}
	if len(colors) > 0 {
		args = append(args, "--filament-colour", strings.Join(colors, ";"))
	}
	if flow, ok := cfgs.Machine["nozzle_volume_type"].([]any); ok && len(flow) > 0 {
		vals := make([]string, len(flow))
		for i, v := range flow {
			vals[i] = str(v)
		}
		args = append(args, "--nozzle-volume-type", strings.Join(vals, ","))
	}
	if len(tops) > 0 {
		// the change the GUI's layer slider stores (CustomGCode::Info::from_json); MultiAsSingle: one extruder, AMS swaps
		type item struct {
			Type     string  `json:"type"`
			PrintZ   float64 `json:"print_z"`
			Extruder int     `json:"extruder"`
			Color    string  `json:"color"`
			Extra    string  `json:"extra"`
		}
		cg := struct {
			Mode   string `json:"mode"`
			Gcodes []item `json:"gcodes"`
		}{Mode: "MultiAsSingle"}
		for i, z := range tops {
			cg.Gcodes = append(cg.Gcodes, item{Type: "ToolChange", PrintZ: z, Extruder: i + 2, Color: colors[i+1]})
		}
		b, _ := json.MarshalIndent(cg, "", " ")
		paths["custom_gcode"] = filepath.Join(work, "custom_gcode.json")
		if err := os.WriteFile(paths["custom_gcode"], b, 0o600); err != nil {
			return nil, errfmt.Wrap(errfmt.ExitConfig, err, "write custom G-code")
		}
		args = append(args, "--load-custom-gcodes", paths["custom_gcode"])
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	logPath := filepath.Join(work, "slicer.log")
	output := []string{"--outputdir", work, "--export-3mf", threemf}
	res, stderr, runErr := runStudio(ctx, st, work, logPath, slices.Concat(args, output, sources))
	if res.ReturnCode == -50 && arrange == "1" && ctx.Err() == nil && supportsEnabled(cfgs.Process) {
		// Studio's arrange keeps a margin for supports (24 mm for tree supports,
		// 6 mm for normal ones), so it cannot place a part that fills the plate
		// and nothing is sliced. Place the part with supports off, then slice
		// that placement with the real settings. Studio still refuses G-code
		// that leaves the plate.
		if placed, err := placeWithoutSupports(ctx, st, cfgs, paths, filPaths, orient, sources[0], work); err == nil {
			args[slices.Index(args, "--arrange")+1] = "0"
			args[slices.Index(args, "--orient")+1] = "0"
			res, stderr, runErr = runStudio(ctx, st, work, logPath, slices.Concat(args, output, []string{placed}))
			cfgs.Notes = append(cfgs.Notes, "The part fills the plate, so it was placed without Bambu Studio's support margin; check in the preview that the supports stay on the plate.")
		}
	}
	if ctx.Err() != nil {
		return nil, errfmt.New(errfmt.ExitSliceFailed, "slicer timed out after 15 minutes").WithHint("simplify the model")
	}
	if runErr != nil || res.ReturnCode != 0 || !exists(filepath.Join(work, threemf)) {
		details := []string{}
		for _, l := range strings.Split(stderr, "\n") {
			l = strings.TrimSpace(l)
			if l != "" && !strings.HasPrefix(l, "[") && !strings.Contains(l, "run found error") {
				details = append(details, l)
			}
		}
		if len(details) > 8 {
			details = details[:8]
		}
		msg := res.ErrorString
		if msg == "" {
			msg = CLIErrors[res.ReturnCode]
		}
		return nil, errfmt.New(errfmt.ExitSliceFailed, "slicer failed (%d): %s %s", res.ReturnCode, msg, strings.Join(details, "; ")).
			WithHint("%s; fix the recipe/--set values; log: %s", or(CLIErrors[res.ReturnCode], "see log"), logPath).
			WithData("return_code", res.ReturnCode).WithData("details", details).WithData("log", logPath)
	}
	if len(models) > 1 && len(res.SlicedPlates) != 1 {
		return nil, errfmt.New(errfmt.ExitSliceFailed, "batch must fit on one plate; slicer produced %d plates", len(res.SlicedPlates)).WithHint("split the batch or reduce model sizes; no outputs published")
	}
	warnings := []string{}
	for _, p := range res.SlicedPlates {
		if p.WarningMessage != "" {
			warnings = append(warnings, p.WarningMessage)
		}
	}
	if req.Strict && len(warnings) > 0 {
		return nil, errfmt.New(errfmt.ExitSliceFailed, "strict slice rejected slicer warnings: %s", strings.Join(warnings, "; ")).
			WithHint("no new slice outputs were published; resolve the warnings and inspect the G-code before printing; log: %s", logPath).
			WithData("warnings", warnings).WithData("log", logPath)
	}
	j, err := job.Inspect(filepath.Join(work, threemf), 1)
	if err != nil {
		if len(req.ObjectFilaments) > 0 {
			return nil, errfmt.Wrap(errfmt.ExitSliceFailed, err, "cannot verify object assignments in the sliced 3MF")
		}
		return nil, err
	}
	if len(req.ObjectFilaments) > 0 {
		if err := checkObjectFilaments(j, modelSources, req.ObjectFilaments, colors); err != nil {
			return nil, err
		}
	} else if err := checkChanges(j, tops, logPath); err != nil {
		return nil, err
	}
	if len(models) > 1 && len(j.Objects) < len(models) {
		return nil, errfmt.New(errfmt.ExitSliceFailed, "batch lost objects: %d inputs but only %d plate objects", len(models), len(j.Objects)).WithHint("check the slicer log; no outputs published")
	}
	png := filepath.Join(out, name+".png")
	if err := extract(filepath.Join(work, threemf), "Metadata/plate_1.png", png); err != nil {
		if req.Strict {
			return nil, errfmt.Wrap(errfmt.ExitSliceFailed, err, "slicer did not produce a plate preview")
		}
		png = ""
	}
	final := filepath.Join(out, threemf)
	if err := move(filepath.Join(work, threemf), final); err != nil {
		return nil, errfmt.Wrap(errfmt.ExitError, err, "move output")
	}
	j, err = job.Inspect(final, 1)
	if err != nil {
		return nil, err
	}
	sum := &Summary{
		Name: name, Recipe: req.Recipe.Name, Description: req.Recipe.Description, Model: model, Models: models, PartSpacingMM: req.PartSpacingMM,
		Gcode3MF: final, PreviewPNG: png, SummaryJSON: filepath.Join(out, name+".summary.json"),
		TimeS: j.PredictionS, Time: j.TotalTime, WeightG: j.WeightG, Layers: j.Layers, Filaments: j.Filaments,
		ObjectFilaments: req.ObjectFilaments, FilamentChanges: j.FilamentChanges, FilamentPresets: cfgs.FilamentPresets,
		BedType: j.BedType, BedTemp: j.BedTemp, NozzleTemp: j.NozzleTemp, NozzleFirst: j.NozzleTempFirst,
		Presets: cfgs.Presets, Overrides: cfgs.Applied, Notes: cfgs.Notes, Warnings: warnings, Settings: j.Settings,
		AutoOrient: req.AutoOrient, SlicerLog: logPath, StudioVersion: st.Version,
		SuggestedSlot: req.SuggestedSlot, Objects: []Object{},
	}
	for n, p := range res.SlicedPlates {
		if n == 0 {
			for _, o := range p.Objects {
				if o.BBox != nil {
					dims := [3]float64{o.BBox.Width, o.BBox.Depth, o.BBox.Height}
					for i := range dims {
						dims[i] = math.Round(dims[i]*100) / 100
					}
					sum.Objects = append(sum.Objects, Object{Name: o.Name, Footprint: dims})
				}
			}
		}
		sum.PrimeTower = sum.PrimeTower || p.FeatureTypeTimes["Prime tower"] > 0
		for _, u := range p.Filaments {
			for i := range sum.Filaments {
				if f := &sum.Filaments[i]; f.Index == u.ID-1 && u.MainUsedG != nil && u.TotalUsedG != nil {
					model, waste := math.Round(*u.MainUsedG*100)/100, math.Round((*u.TotalUsedG-*u.MainUsedG)*100)/100
					f.ModelG, f.WasteG = &model, &waste
				}
			}
		}
	}
	b, _ := json.MarshalIndent(sum, "", "  ")
	if err := os.WriteFile(sum.SummaryJSON, b, 0o600); err != nil {
		return nil, errfmt.Wrap(errfmt.ExitError, err, "write summary")
	}
	return sum, nil
}

// Studio groups copies of a model together. Compare counts by model and filament,
// not the order in which objects appear on the plate.
func checkObjectFilaments(j *job.Job, sources []string, ids []int, colors []string) error {
	if len(j.Filaments) != len(colors) || len(j.FilamentChanges) == 0 || len(j.ObjectFilaments) != len(ids) {
		return errfmt.New(errfmt.ExitSliceFailed, "could not verify --object-filament in the sliced G-code").WithHint("use one object per input file and check the slicer log; no outputs published")
	}
	for i, f := range j.Filaments {
		if f.Index != i || !strings.EqualFold(f.Color, colors[i]) {
			return errfmt.New(errfmt.ExitSliceFailed, "slicer did not preserve filament %d (%s)", i+1, colors[i])
		}
	}
	type assignment struct {
		name     string
		filament int
	}
	expected := map[assignment]int{}
	for i, path := range sources {
		expected[assignment{filepath.Base(path), ids[i]}]++
	}
	for i, name := range j.Objects {
		key := assignment{name, j.ObjectFilaments[i]}
		expected[key]--
		if expected[key] < 0 {
			return errfmt.New(errfmt.ExitSliceFailed, "unexpected object assignment in G-code: %s uses filament %d", name, key.filament).WithHint("check --object-filament and the model names; no outputs published")
		}
	}
	return nil
}

// checkChanges reads the filament changes back from the sliced G-code. Bambu Studio drops a ToolChange without a word
// when the plate mode doesn't fit (ToolOrdering.cpp), so the G-code is the only proof the change is there.
func checkChanges(j *job.Job, tops []float64, logPath string) error {
	want := make([]job.FilamentChange, len(tops))
	for i, z := range tops {
		want[i] = job.FilamentChange{Z: z, Filament: i + 2}
	}
	got := make([]job.FilamentChange, len(j.FilamentChanges))
	for i, c := range j.FilamentChanges {
		got[i] = job.FilamentChange{Z: round3(c.Z), Filament: c.Filament}
	}
	if !slices.Equal(got, want) {
		return errfmt.New(errfmt.ExitSliceFailed, "the slicer did not place the filament change(s) as asked: wanted %v, G-code has %v", want, j.FilamentChanges).
			WithHint("nothing was written to the output dir; check the model height and the log: %s", logPath).
			WithData("wanted", want).WithData("filament_changes", j.FilamentChanges).WithData("log", logPath)
	}
	return nil
}

// runStudio runs one Studio CLI invocation in work and reads its result.json.
func runStudio(ctx context.Context, st *Studio, work, logPath string, args []string) (result, string, error) {
	_ = os.Remove(filepath.Join(work, "result.json"))
	cmd := exec.CommandContext(ctx, st.Binary, args...) //nolint:gosec // discovered slicer binary, validated args
	cmd.Dir = work
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	_ = os.WriteFile(logPath, []byte(stdout.String()+stderr.String()), 0o600)

	var res result
	res.ReturnCode = 1
	if b, err := os.ReadFile(filepath.Join(work, "result.json")); err == nil { //nolint:gosec // work dir
		_ = json.Unmarshal(b, &res)
	} else if runErr == nil {
		res.ReturnCode = 0
	}
	return res, stderr.String(), runErr
}

func supportsEnabled(process map[string]any) bool {
	v := str(process["enable_support"])
	return v == "1" || v == "true"
}

// placeWithoutSupports has Studio arrange src with supports off and returns the
// project holding that placement. Nothing is sliced.
func placeWithoutSupports(ctx context.Context, st *Studio, cfgs *Configs, paths map[string]string, filPaths []string, orient, src, work string) (string, error) {
	process := maps.Clone(cfgs.Process)
	process["enable_support"] = "0"
	b, _ := json.MarshalIndent(process, "", " ")
	processPath := filepath.Join(work, "placement-process.json")
	if err := os.WriteFile(processPath, b, 0o600); err != nil {
		return "", errfmt.Wrap(errfmt.ExitConfig, err, "write placement config")
	}
	placed := filepath.Join(work, "placed.3mf")
	if err := os.Remove(placed); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", errfmt.Wrap(errfmt.ExitConfig, err, "remove stale placement")
	}
	args := []string{
		"--arrange", "1", "--orient", orient, "--allow-rotations=0", "--avoid-extrusion-cali-region",
		"--load-settings", paths["machine"] + ";" + processPath, "--load-filaments", strings.Join(filPaths, ";"),
		"--outputdir", work, "--export-3mf", "placed.3mf", src,
	}
	cmd := exec.CommandContext(ctx, st.Binary, args...) //nolint:gosec // discovered slicer binary, validated args
	cmd.Dir = work
	data, err := cmd.CombinedOutput()
	_ = os.WriteFile(filepath.Join(work, "placement.log"), data, 0o600)
	if err != nil || !exists(placed) {
		return "", errors.New("Studio could not place the part with supports off")
	}
	return placed, nil
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func copyModel(src, work string) (string, error) {
	in, err := os.Open(src) //nolint:gosec // validated model path
	if err != nil {
		return "", errfmt.Wrap(errfmt.ExitConfig, err, "read model")
	}
	defer func() { _ = in.Close() }()
	out, err := os.CreateTemp(work, "model-*"+filepath.Ext(src))
	if err != nil {
		return "", errfmt.Wrap(errfmt.ExitConfig, err, "create model copy")
	}
	_, copyErr := io.Copy(out, in)
	if err := errors.Join(copyErr, out.Close()); err != nil {
		_ = os.Remove(out.Name())
		return "", errfmt.Wrap(errfmt.ExitConfig, err, "copy model")
	}
	return out.Name(), nil
}

func move(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src) //nolint:gosec // our work dir
	if err != nil {
		return err //nolint:wrapcheck // wrapped by caller
	}
	defer func() { _ = in.Close() }()
	o, err := os.Create(dst) //nolint:gosec // output dir chosen by user
	if err != nil {
		return err //nolint:wrapcheck // wrapped by caller
	}
	if _, err := io.Copy(o, in); err != nil {
		_ = o.Close()
		return err //nolint:wrapcheck // wrapped by caller
	}
	return o.Close() //nolint:wrapcheck // wrapped by caller
}

func extract(zipPath, member, dst string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err //nolint:wrapcheck // best effort
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		if f.Name != member {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err //nolint:wrapcheck // best effort
		}
		defer func() { _ = rc.Close() }()
		b, err := io.ReadAll(io.LimitReader(rc, 64<<20))
		if err != nil {
			return err //nolint:wrapcheck // best effort
		}
		return os.WriteFile(dst, b, 0o600) //nolint:wrapcheck // best effort
	}
	return errors.New("not found")
}
