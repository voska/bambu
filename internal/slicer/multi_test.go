package slicer

import (
	"context"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/voska/bambu/internal/errfmt"
	"github.com/voska/bambu/internal/job"
	"github.com/voska/bambu/internal/recipe"
	"github.com/voska/bambu/internal/testutil"
)

func TestMultiModelArrange(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "studio.sh")
	_ = os.WriteFile(bin, []byte(fakeStudio), 0o755)
	t.Setenv("FAKE_3MF", testutil.Write(t, dir, "prepared", testutil.Opts{Objects: []string{"one.stl", "two.stl", "three.stl"}}))
	t.Setenv("FAKE_ARGS", filepath.Join(dir, "args"))
	r := req(recipe.Recipe{Name: "t", Process: "0.20mm Standard", Filament: "Bambu PLA Basic"})
	r.Name, r.OutDir, r.WorkDir = "batch", filepath.Join(dir, "out"), filepath.Join(dir, "work")
	for _, name := range []string{"one.stl", "two.stl", "three.stl"} {
		path := filepath.Join(dir, name)
		_ = os.WriteFile(path, []byte("solid x\nendsolid x\n"), 0o600)
		r.Models = append(r.Models, path)
	}
	sum, err := Run(context.Background(), &Studio{Binary: bin}, index(t), r)
	if err != nil {
		t.Fatal(err)
	}
	args := readArgs(t)
	if !strings.Contains(args, "--arrange\n0\n") || !strings.Contains(args, "arranged.3mf") || sum.PartSpacingMM < 3 || len(sum.Models) != 3 || sum.AutoOrient {
		t.Fatalf("summary=%+v args=%s", sum, args)
	}
	r.PartSpacingMM = 2
	if _, err := Run(context.Background(), &Studio{Binary: bin}, index(t), r); errfmt.As(err).Code != errfmt.ExitUsage {
		t.Fatalf("unsafe spacing: %v", err)
	}
	r.PartSpacingMM = 3
	r.Models = append(r.Models, filepath.Join(dir, "missing.stl"))
	if _, err := Run(context.Background(), &Studio{Binary: bin}, index(t), r); errfmt.As(err).Code != errfmt.ExitNotFound {
		t.Fatalf("missing input: %v", err)
	}
}

func TestObjectFilaments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "studio.sh")
	_ = os.WriteFile(bin, []byte(fakeStudio), 0o755)
	t.Setenv("FAKE_ARGS", filepath.Join(dir, "args"))
	r := req(recipe.Recipe{Name: "t", Process: "0.20mm Standard", Filament: "Bambu PLA Basic"})
	r.Filaments, r.Colors = []string{"Generic PLA", "Bambu PLA Basic"}, []string{"ffffff", "#FF6A13"}
	r.ObjectFilaments = []int{2, 1, 1}
	r.Name, r.OutDir, r.WorkDir = "batch", filepath.Join(dir, "out"), filepath.Join(dir, "work")
	for _, name := range []string{"one.stl", "two.stl", "one.stl"} {
		path := filepath.Join(dir, name)
		_ = os.WriteFile(path, []byte("solid x\nendsolid x\n"), 0o600)
		r.Models = append(r.Models, path)
	}
	opts := testutil.Opts{
		Objects:   []string{"one.stl", "one.stl", "two.stl"},
		Filaments: []string{"PLA:GFL99:2", "PLA:GFA00:3"}, Colors: []string{"#FFFFFF", "#FF6A13"},
		Gcode: "M83\nT1\nT1000\n; layer num/total_layer_count: 1/2\n; OBJECT_ID: 1\nG1 X50 Y50\nG1 X51 Y50 E1\n" +
			"; FEATURE: Prime tower\nT0\nG1 X60 Y50 E1\n; OBJECT_ID: 3\nG1 X61 Y50 E1\n; OBJECT_ID: 2\nG1 X62 Y50 E1\n" +
			"; layer num/total_layer_count: 2/2\n; OBJECT_ID: 3\nG1 X61 Y50 E1\n; OBJECT_ID: 2\nG1 X62 Y50 E1\nT1\n; OBJECT_ID: 1\nG1 X51 Y50 E1\n",
	}
	run := func(t *testing.T, fixture testutil.Opts) (*Summary, error) {
		t.Setenv("FAKE_3MF", testutil.Write(t, dir, "prepared", fixture))
		return Run(context.Background(), &Studio{Binary: bin}, index(t), r)
	}
	sum, err := run(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(os.Getenv("FAKE_ARGS") + ".arrange")
	for _, arg := range []string{"--allow-multicolor-oneplate\n", "--load-filament-ids\n2,1,1\n", "--filament-colour\n#FFFFFF;#FF6A13\n"} {
		if !strings.Contains(string(b), arg) {
			t.Errorf("missing %q in %s", arg, b)
		}
	}
	if strings.Contains(readArgs(t), "--load-custom-gcodes") || len(sum.FilamentChanges) != 2 || !slices.Equal(sum.ObjectFilaments, r.ObjectFilaments) {
		t.Fatalf("batch assignments=%v changes=%v", sum.ObjectFilaments, sum.FilamentChanges)
	}
	t.Run("different files with the same name", func(t *testing.T) {
		other := filepath.Join(t.TempDir(), "one.stl")
		if err := os.WriteFile(other, []byte("solid other\nendsolid other\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r.Models[2] = other
		defer func() { r.Models[2] = r.Models[0] }()
		r.OutDir = t.TempDir()
		// The fake still reports two copies of the first file.
		if _, err := run(t, opts); err == nil || errfmt.As(err).Code != errfmt.ExitSliceFailed {
			t.Fatalf("ambiguous model identity: %v", err)
		}
	})
	for name, change := range map[string]func(*testutil.Opts){
		"swapped":    func(o *testutil.Opts) { o.Objects[0], o.Objects[2] = o.Objects[2], o.Objects[0] },
		"mixed":      func(o *testutil.Opts) { o.Gcode += "T0\nG1 X53 Y50 E1\n" },
		"unknown ID": func(o *testutil.Opts) { o.Gcode += "; OBJECT_ID: 100\nG1 X53 Y50 E1\n" },
		"no G-code":  func(o *testutil.Opts) { o.NoGcode = true },
		"missing":    func(o *testutil.Opts) { o.Filaments = o.Filaments[:1] },
		"colour":     func(o *testutil.Opts) { o.Colors = []string{"#000000", "#FF6A13"} },
	} {
		t.Run(name, func(t *testing.T) {
			fixture := opts
			fixture.Objects = slices.Clone(opts.Objects)
			change(&fixture)
			r.OutDir = t.TempDir()
			if _, err := run(t, fixture); err == nil || errfmt.As(err).Code != errfmt.ExitSliceFailed {
				t.Fatalf("want slice failure: %v", err)
			}
			if files, _ := os.ReadDir(r.OutDir); len(files) > 0 {
				t.Fatalf("published %v", files)
			}
		})
	}
}

func TestObjectFilamentPairCounts(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	models := []string{"parts/one.stl", "parts/two.stl", "parts/three.stl"}
	colors := []string{"#FFFFFF", "#FF6A13"}
	for trial := range 100 {
		sources := []string{models[0], models[0], models[0], models[1]}
		ids := []int{1, 1, 2, 2}
		for range rng.IntN(20) {
			sources = append(sources, models[rng.IntN(len(models))])
			ids = append(ids, 1+rng.IntN(len(colors)))
		}

		plate := &job.Job{
			Filaments:       []job.Filament{{Index: 0, Color: colors[0]}, {Index: 1, Color: colors[1]}},
			FilamentChanges: []job.FilamentChange{{Layer: 1, Z: 0.2, Filament: 2}},
		}
		order := rng.Perm(len(sources))
		for _, i := range order {
			plate.Objects = append(plate.Objects, filepath.Base(sources[i]))
			plate.ObjectFilaments = append(plate.ObjectFilaments, ids[i])
		}
		if err := checkObjectFilaments(plate, sources, ids, colors); err != nil {
			t.Fatalf("trial %d: rejected permutation %v: %v", trial, order, err)
		}

		// Move one copy to the other filament, keeping every distinct pair present.
		plate.ObjectFilaments[slices.Index(order, 0)] = 2
		if err := checkObjectFilaments(plate, sources, ids, colors); err == nil || errfmt.As(err).Code != errfmt.ExitSliceFailed {
			t.Fatalf("trial %d: changed pair counts, want exit 11, got %v", trial, err)
		}
	}
}

func TestInvalidObjectFilaments(t *testing.T) {
	for _, ids := range [][]int{{1}, {1, 2, 1}, {0, 2}, {1, 3}, {1, 1}, {1, 2}} {
		r := Request{Models: []string{"a.stl", "b.stl"}, Filaments: []string{"f", "f"}, Colors: []string{"000000", "FFFFFF"}, ObjectFilaments: ids}
		if slices.Equal(ids, []int{1, 2}) {
			r.ChangeZs = []float64{1}
		}
		if _, err := checkFilaments(r); err == nil || errfmt.As(err).Code != errfmt.ExitUsage {
			t.Errorf("accepted %v with heights %v", ids, r.ChangeZs)
		}
	}
}
