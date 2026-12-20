package cmd

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/voska/bambu/internal/errfmt"
	"github.com/voska/bambu/internal/output"
	"github.com/voska/bambu/internal/printer"
	"github.com/voska/bambu/internal/recipe"
	"github.com/voska/bambu/internal/slicer"
)

// SliceCmd slices a model.
type SliceCmd struct {
	Models         []string  `arg:"" name:"model" help:"Model files (.stl, .3mf, .obj, .amf, .step/.stp with CadQuery)." type:"path"`
	Recipe         string    `short:"r" required:"" help:"Recipe name (see: bambu recipe list)."`
	Filament       []string  `short:"f" sep:"none" help:"Filament preset to use instead of the recipe's (e.g. \"Generic PLA\", \"Bambu PLA Matte\"). Repeat once per filament in project order."`
	Color          []string  `name:"color" aliases:"colour" sep:"none" placeholder:"RRGGBB" help:"Spool colour per --filament, same order (e.g. FFFFFF). Required with two or more filaments: Bambu Studio sizes the purge between them from the colours."`
	ObjectFilament []int     `name:"object-filament" sep:"," placeholder:"INDEX" help:"One 1-based --filament index per input model, e.g. 1,1,2. Mutually exclusive with --filament-change-z."`
	ChangeZ        []float64 `name:"filament-change-z" sep:"none" placeholder:"Z" help:"The next --filament starts on the first layer above Z mm (the top of the previous filament's last layer); the AMS swaps automatically. Once per filament after the first."`
	Set            []string  `short:"s" sep:"none" help:"Override a Bambu Studio setting: key=value (repeatable; comma-separated batches and JSON lists supported)." placeholder:"KEY=VALUE"`
	Name           string    `short:"n" help:"Output base name (default <model>-<recipe>)."`
	Out            string    `short:"o" help:"Output directory (default: config output_dir, else current dir)." type:"path"`
	PartSpacingMM  float64   `name:"part-spacing" default:"3" placeholder:"MM" help:"Minimum spacing between objects in a batch, in mm (at least 3)."`
	AutoOrient     bool      `name:"auto-orient" help:"Let the slicer re-orient the model (default: keep the model's orientation)."`
	Slot           string    `help:"Record the intended AMS slot in the summary; send still requires --slot."`
	Strict         bool      `help:"Require a plate preview and reject slicer warnings before publishing outputs."`
}

// Run executes the command.
func (c *SliceCmd) Run(g *Globals) error {
	if c.PartSpacingMM < 3 || math.IsNaN(c.PartSpacingMM) || math.IsInf(c.PartSpacingMM, 0) {
		return errfmt.New(errfmt.ExitUsage, "--part-spacing must be finite and at least 3 mm")
	}

	if c.Slot != "" {
		tray, err := printer.ParseSlot(c.Slot)
		if err != nil {
			return errfmt.Wrap(errfmt.ExitUsage, err, "bad --slot")
		}
		c.Slot = printer.TrayLabel(tray)
	}
	p, err := g.Target()
	if err != nil {
		return err
	}
	m, err := model(p)
	if err != nil {
		return err
	}
	r, err := recipe.Get(g.RecipesDir(), c.Recipe)
	if err != nil {
		return err
	}
	st, ix, err := g.Studio()
	if err != nil {
		return err
	}
	cfg, _ := g.ConfigFile()
	name := c.Name
	if name == "" {
		stem := strings.TrimSuffix(filepath.Base(c.Models[0]), filepath.Ext(c.Models[0]))
		name = stem + "-" + r.Name
	}
	name = slicer.SafeName(name)
	if name == "" {
		return errfmt.New(errfmt.ExitUsage, "invalid --name").WithHint("use letters, digits, . _ -")
	}
	out := c.Out
	if out == "" && cfg.OutputDir != "" {
		out = expand(cfg.OutputDir)
	}
	if out == "" {
		out = "."
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = os.TempDir()
	}
	g.Out.Hint("slicing %s with %s for %s (%s %s mm)…", filepath.Base(c.Models[0]), r.Name, p.Name, m.Alias, p.NozzleString())
	st.DetectVersion(g.Ctx)
	sum, err := slicer.Run(g.Ctx, st, ix, slicer.Request{
		Models: c.Models, PartSpacingMM: c.PartSpacingMM, Recipe: r, MachinePreset: m.MachinePreset(p.NozzleString()), Plate: p.Plate,
		Filaments: c.Filament, Colors: c.Color, ChangeZs: c.ChangeZ, ObjectFilaments: c.ObjectFilament, Sets: c.Set, Name: name, OutDir: out,
		WorkDir: filepath.Join(cache, "bambu", "slice", name), AutoOrient: c.AutoOrient,
		StepPython: expand(cfg.Slicer.StepPython), SuggestedSlot: c.Slot, Strict: c.Strict,
	})
	if err != nil {
		return err
	}
	return g.Out.Print(output.View{
		Data:  sum,
		Human: func(h *output.Human) { humanSlice(h, sum) },
		Plain: [][]string{
			{"name", "gcode_3mf", "time_s", "weight_g", "layers", "filament_id", "bed_type"},
			{sum.Name, sum.Gcode3MF, strconv.Itoa(sum.TimeS), fmt.Sprintf("%.2f", sum.WeightG), strconv.Itoa(sum.Layers), firstFilamentID(sum), sum.BedType},
		},
		Quiet: sum.Gcode3MF,
	})
}

func firstFilamentID(s *slicer.Summary) string {
	if len(s.Filaments) > 0 {
		return s.Filaments[0].FilamentID
	}
	return ""
}

func humanSlice(h *output.Human, s *slicer.Summary) {
	f := struct{ Type, ID string }{}
	if len(s.Filaments) > 0 {
		f.Type, f.ID = s.Filaments[0].Type, s.Filaments[0].FilamentID
	}
	h.Line("%s  %s", h.Good("sliced"), h.Bold(s.Name))
	h.Line("  time      %s  (%d s)", s.Time, s.TimeS)
	h.Line("  filament  %.2f g %s (%s)   layers %d", s.WeightG, f.Type, f.ID, s.Layers)
	h.Line("  temps     bed %s C (%s)   nozzle %s C, first layer %s C", s.BedTemp, s.BedType, s.NozzleTemp, s.NozzleFirst)
	h.Line("  presets   %s | %s | %s", s.Presets["machine"], s.Presets["process"], strings.Join(s.FilamentPresets, " + "))
	if len(s.Filaments) > 1 {
		for _, f := range s.Filaments {
			line := fmt.Sprintf("  filament %d  %s %s %s  %.2f g", f.Index+1, f.Type, f.FilamentID, f.Color, f.UsedG)
			if f.ModelG != nil && f.WasteG != nil {
				line += fmt.Sprintf(" (model %.2f + purge/prime tower %.2f)", *f.ModelG, *f.WasteG)
			}
			h.Line("%s", line)
		}
		if len(s.ObjectFilaments) > 0 {
			for i, f := range s.ObjectFilaments {
				h.Line("  object %d  %s uses filament %d", i+1, filepath.Base(s.Models[i]), f)
			}
			h.Line("  changes   %d automatic AMS swaps", len(s.FilamentChanges))
		} else {
			for _, c := range s.FilamentChanges {
				h.Line("  change    filament %d from layer %d (Z %g), automatic AMS swap", c.Filament, c.Layer, c.Z)
			}
		}
	}
	keys := make([]string, 0, len(s.Settings))
	for k := range s.Settings {
		if k != "nozzle_temperature" && k != "nozzle_temperature_initial_layer" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, flat(s.Settings[k])))
	}
	h.Line("  settings  %s", strings.Join(parts, ", "))
	for _, o := range s.Objects {
		h.Line("  object    %s: footprint incl. brim %g x %g x %g mm", o.Name, o.Footprint[0], o.Footprint[1], o.Footprint[2])
	}
	for _, n := range s.Notes {
		h.Line("  %s  %s", h.Warn("note"), n)
	}
	for _, w := range s.Warnings {
		h.Line("  %s  %s", h.Warn("warning"), w)
	}
	h.Line("  3mf       %s", s.Gcode3MF)
	h.Line("  preview   %s", s.PreviewPNG)
	h.Line("  summary   %s", s.SummaryJSON)
}

func flat(v any) string {
	if a, ok := v.([]any); ok {
		parts := make([]string, len(a))
		for i, x := range a {
			parts[i] = fmt.Sprint(x)
		}
		if len(parts) > 1 && allSame(parts) {
			return parts[0]
		}
		return strings.Join(parts, "/")
	}
	return fmt.Sprint(v)
}

func allSame(p []string) bool {
	for _, x := range p {
		if x != p[0] {
			return false
		}
	}
	return true
}
