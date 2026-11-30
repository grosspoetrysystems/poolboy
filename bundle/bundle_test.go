package bundle

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestOKFVersion(t *testing.T) {
	if v, ok := (&Bundle{Spec: "0.1"}).OKFVersion(); !ok || v != "0.1" {
		t.Errorf("OKFVersion(0.1) = %q, %v; want 0.1, true", v, ok)
	}
	if _, ok := (&Bundle{Spec: "9.9"}).OKFVersion(); ok {
		t.Errorf("unknown spec should not embed OKF")
	}
}

// loadConfig writes a poolboy.toml and loads it, returning the bundle or the error.
func loadConfig(t *testing.T, toml string) (*Bundle, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "poolboy.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	return Discover(dir)
}

func mustLoad(t *testing.T, toml string) *Bundle {
	t.Helper()
	b, err := loadConfig(t, toml)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestLoadConfig(t *testing.T) {
	b := mustLoad(t, `
spec = "0.1"
types = ["note", "concept"]   # a trailing comment
ignore = ["AGENTS.md", "../PRD.md"]
ignore_orphans = ["backlog/**"]
`)
	if b.Spec != "0.1" {
		t.Errorf("spec=%q", b.Spec)
	}
	if !reflect.DeepEqual(b.Types, []string{"note", "concept"}) {
		t.Errorf("types=%#v", b.Types)
	}
	if !reflect.DeepEqual(b.Ignore, []string{"AGENTS.md", "../PRD.md"}) {
		t.Errorf("ignore=%#v", b.Ignore)
	}
	if !reflect.DeepEqual(b.IgnoreOrphans, []string{"backlog/**"}) {
		t.Errorf("ignore_orphans=%#v", b.IgnoreOrphans)
	}
	if b.Unknown != nil {
		t.Errorf("a clean config should have no unknown keys, got %#v", b.Unknown)
	}
}

func TestLandingConfigFromSiblingFile(t *testing.T) {
	// Absent landing.toml leaves every field unset so the compiler applies its
	// own defaults; it is not an error and adds no unknown keys.
	b := mustLoad(t, `spec = "0.2"`)
	if b.Landing.Title != nil || b.Landing.Mark != nil || b.Landing.Style.ButtonText != nil {
		t.Errorf("absent landing.toml should leave fields nil, got %#v", b.Landing)
	}
	if b.Unknown != nil {
		t.Errorf("absent landing.toml should not warn, got %#v", b.Unknown)
	}

	// A sibling landing.toml populates Landing, hoisting [landing] fields to the
	// top level and [landing.style] to [style].
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "poolboy.toml"), []byte(`spec = "0.2"`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "landing.toml"), []byte("title = \"Acme Docs\"\nmark = \"\"\n[style]\nbutton_text = \"#ff0000\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	if b.Landing.Title == nil || *b.Landing.Title != "Acme Docs" {
		t.Errorf("title=%v, want Acme Docs", b.Landing.Title)
	}
	// An explicit empty string is preserved (distinct from absent), so the
	// compiler can hide the mark rather than fall back to its default.
	if b.Landing.Mark == nil || *b.Landing.Mark != "" {
		t.Errorf("mark=%v, want explicit empty", b.Landing.Mark)
	}
	if b.Landing.Style.ButtonText == nil || *b.Landing.Style.ButtonText != "#ff0000" {
		t.Errorf("style.button_text=%v", b.Landing.Style.ButtonText)
	}
	if b.Unknown != nil {
		t.Errorf("clean landing.toml should not warn, got %#v", b.Unknown)
	}

	// A typo in landing.toml is inert, so surface it under its file, prefixed to
	// distinguish it from a poolboy.toml key.
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "poolboy.toml"), []byte(`spec = "0.2"`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "landing.toml"), []byte("titel = \"x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err = Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(b.Unknown, "landing.toml:titel") {
		t.Errorf("unknown=%#v, want landing.toml:titel", b.Unknown)
	}
}

func TestOutputDefaultsOutsideCorpusScan(t *testing.T) {
	b, err := loadConfig(t, `spec = "0.2"`)
	if err != nil {
		t.Fatal(err)
	}
	if b.Output != "dist" || b.Dir != b.Root {
		t.Fatalf("defaults = output %q, root %q, corpus %q", b.Output, b.Root, b.Dir)
	}
}

func TestOutputOverlapRejected(t *testing.T) {
	if _, err := loadConfig(t, `spec = "0.2"
corpus = "docs"
output = "."
`); err == nil {
		t.Fatal("output containing corpus should be rejected")
	}
}

func TestResolveResourcePath(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	doc := filepath.Join(root, "concepts", "architecture.md")
	tests := []struct {
		raw  string
		want string
	}{
		{"../internal/compiler/build.go", filepath.Join(root, "internal", "compiler", "build.go")},
		{"./notes.md", filepath.Join(root, "concepts", "notes.md")},
		{"src/routes.go", filepath.Join(root, "src", "routes.go")},
		{"/src/routes.go", filepath.Join(root, "src", "routes.go")},
	}
	for _, tc := range tests {
		got, err := ResolveResourcePath(root, doc, tc.raw)
		if err != nil {
			t.Fatalf("ResolveResourcePath(%q): %v", tc.raw, err)
		}
		if got != tc.want {
			t.Errorf("ResolveResourcePath(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	if got := NormalizeResource(`  "../internal\build.go"  `); got != "../internal/build.go" {
		t.Errorf("NormalizeResource = %q", got)
	}
}

func TestReservedOutputRejected(t *testing.T) {
	for _, reserved := range []string{".git", ".poolboy", "build/.git"} {
		if _, err := loadConfig(t, "spec = \"0.2\"\noutput = \""+reserved+"\"\n"); err == nil {
			t.Errorf("reserved output %q was accepted", reserved)
		}
	}
}

// A line-based reader saw `types = [` and produced an empty list, which reads as
// "no vocabulary declared" and so allowed every type — the opposite of what the
// author wrote, with nothing reported.
func TestMultilineArray(t *testing.T) {
	b := mustLoad(t, `
spec = "0.1"
types = [
  "task",
  "note",
]
`)
	if !reflect.DeepEqual(b.Types, []string{"task", "note"}) {
		t.Errorf("types=%#v, want the two declared types", b.Types)
	}
	if b.KnownType("bogus") {
		t.Error("a declared vocabulary must reject an undeclared type")
	}
}

// The namespace is space granted to other tools: never validated, never warned
// about, and never mistaken for bundle config.
func TestToolNamespaceIsOpaque(t *testing.T) {
	b := mustLoad(t, `
spec = "0.1"
types = ["task", "note"]

[tool.wikiview]
default_board = "/backlog"

[[tool.wikiview.board]]
path = "/backlog"
columns = ["todo", "done"]

[tool.other]
types = ["this", "must", "not", "leak"]
`)
	if len(b.Unknown) != 0 {
		t.Errorf("[tool.*] must not warn, got %#v", b.Unknown)
	}
	// A line reader treated every key as top-level, so a tool's `types` silently
	// replaced the bundle's vocabulary.
	if !reflect.DeepEqual(b.Types, []string{"task", "note"}) {
		t.Errorf("a tool table leaked into bundle config: types=%#v", b.Types)
	}
	if got := b.Tools(); !reflect.DeepEqual(got, []string{"other", "wikiview"}) {
		t.Errorf("Tools() = %v", got)
	}
}

func TestDecodeTool(t *testing.T) {
	b := mustLoad(t, `
spec = "0.1"

[tool.wikiview]
default_board = "/backlog"

[[tool.wikiview.board]]
path = "/backlog"
where = ["type=task"]
columns = ["todo", "done"]
`)
	var cfg struct {
		DefaultBoard string `toml:"default_board"`
		Board        []struct {
			Path    string   `toml:"path"`
			Where   []string `toml:"where"`
			Columns []string `toml:"columns"`
		} `toml:"board"`
	}
	found, err := b.DecodeTool("wikiview", &cfg)
	if err != nil || !found {
		t.Fatalf("DecodeTool: found=%v err=%v", found, err)
	}
	if cfg.DefaultBoard != "/backlog" || len(cfg.Board) != 1 {
		t.Fatalf("decoded %+v", cfg)
	}
	if got := cfg.Board[0]; got.Path != "/backlog" ||
		!reflect.DeepEqual(got.Where, []string{"type=task"}) ||
		!reflect.DeepEqual(got.Columns, []string{"todo", "done"}) {
		t.Errorf("board = %+v", got)
	}
	// An absent table is not an error; it is a bundle that does not use the tool.
	if found, err := b.DecodeTool("absent", &cfg); found || err != nil {
		t.Errorf("absent tool: found=%v err=%v", found, err)
	}
}

func TestUnknownKeysReportFullPath(t *testing.T) {
	// A renamed field (the old `skip`) or a typo is inert, so surface it rather
	// than let the author assume it took effect.
	b := mustLoad(t, `
spec = "0.1"
skip = ["AGENTS.md"]
tpyes = ["note"]

[nested]
key = "value"
`)
	// The shallowest unrecognized key only: [nested] is flagged, its contents are
	// implied.
	if want := []string{"skip", "tpyes", "nested"}; !reflect.DeepEqual(b.Unknown, want) {
		t.Errorf("unknown=%#v, want %#v", b.Unknown, want)
	}

	// A key nested under a *recognized* table still reports its full path, since
	// a bare "key" cannot be found in a file with several tables.
	b = mustLoad(t, "spec = \"0.1\"\n\n[tool.x]\nfine = 1\n\n[nested]\na = 1\nb = 2\n")
	if !slices.Contains(b.Unknown, "nested") || slices.Contains(b.Unknown, "nested.a") {
		t.Errorf("unknown=%#v", b.Unknown)
	}
}

// Reading half a config and carrying on produces confidently wrong answers: the
// config decides what is an entry and which types are valid.
func TestMalformedConfigIsAnError(t *testing.T) {
	for _, tc := range []struct{ name, toml string }{
		{"unterminated array", "spec = \"0.1\"\ntypes = [\"a\", \n"},
		{"bare token", "spec = \"0.1\"\ntypes = [note, concept]\n"},
		{"missing value", "spec =\n"},
		{"junk line", "spec = \"0.1\"\nthis is not toml\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadConfig(t, tc.toml); err == nil {
				t.Error("malformed poolboy.toml should not load silently")
			}
		})
	}
}

func TestKnownType(t *testing.T) {
	b := &Bundle{Types: []string{"note", "concept"}}
	for _, ty := range []string{"note", "concept"} {
		if !b.KnownType(ty) {
			t.Errorf("%q should be known", ty)
		}
	}
	// With a declared vocabulary, an undeclared type is unknown.
	for _, ty := range []string{"index", "log", "bogus"} {
		if b.KnownType(ty) {
			t.Errorf("%q is not a declared content type", ty)
		}
	}
	// No declared vocabulary (opt-in): every type is allowed.
	none := &Bundle{}
	for _, ty := range []string{"note", "anything", "made-up"} {
		if !none.KnownType(ty) {
			t.Errorf("%q should be allowed when no vocabulary is declared", ty)
		}
	}
}

func TestDiscoverWalksUp(t *testing.T) {
	root := t.TempDir()
	writeTOML(t, root)
	deep := filepath.Join(root, "a", "b") // content lives at the bundle root, no wiki/ subfolder
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	p := mustDiscover(t, deep)
	if realpath(t, p.Dir) != realpath(t, root) {
		t.Errorf("Dir=%q want %q", p.Dir, root)
	}
	if p.Spec != "0.1" {
		t.Errorf("spec=%q", p.Spec)
	}
}

func TestDiscoverExactDir(t *testing.T) {
	root := t.TempDir()
	writeTOML(t, root)
	p := mustDiscover(t, root) // poolboy.toml is right here, no walking
	if realpath(t, p.Dir) != realpath(t, root) {
		t.Errorf("Dir=%q want %q", p.Dir, root)
	}
}

func TestDiscoverNotFound(t *testing.T) {
	if _, err := Discover(t.TempDir()); err != ErrNotFound {
		t.Errorf("err=%v want ErrNotFound", err)
	}
}

func TestDiscoverPartialAllowsOnlyMissingCorpus(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "poolboy.toml"), []byte("spec=\"0.1\"\ncorpus=\"docs\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Discover(root); err == nil || !strings.Contains(err.Error(), "corpus directory does not exist") {
		t.Fatalf("Discover error = %v", err)
	}
	b, err := DiscoverPartial(root)
	if err != nil {
		t.Fatal(err)
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if b.Dir != filepath.Join(canonicalRoot, "docs") {
		t.Fatalf("Dir = %q", b.Dir)
	}
}

func TestDecodeToolTypeError(t *testing.T) {
	b := mustLoad(t, `
[tool.example]
count = "not an integer"
`)
	var cfg struct {
		Count int `toml:"count"`
	}
	found, err := b.DecodeTool("example", &cfg)
	if !found || err == nil || !strings.Contains(err.Error(), "[tool.example]") {
		t.Fatalf("DecodeTool type mismatch: found=%v err=%v", found, err)
	}
}

func TestDiscoverStartsAtFile(t *testing.T) {
	root := t.TempDir()
	writeTOML(t, root)
	file := filepath.Join(root, "note.md")
	if err := os.WriteFile(file, []byte("note"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := Discover(file)
	if err != nil {
		t.Fatal(err)
	}
	if b.Root != realpath(t, root) {
		t.Fatalf("Root = %q, want %q", b.Root, root)
	}
}

func TestDiscoverRejectsUnsafeConfigEntries(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "actual.toml")
		if err := os.WriteFile(target, []byte("spec = \"0.2\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(root, "poolboy.toml")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := Discover(root); err == nil || !strings.Contains(err.Error(), "must not be a symlink") {
			t.Fatalf("Discover symlink config error = %v", err)
		}
	})
	t.Run("directory", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "poolboy.toml"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := Discover(root); err == nil || !strings.Contains(err.Error(), "is a directory") {
			t.Fatalf("Discover directory config error = %v", err)
		}
	})
}

func TestConfigPathAndNameValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		toml string
		want string
	}{
		{"absolute corpus", "corpus = \"/docs\"\n", "corpus must be project-relative"},
		{"escaping corpus", "corpus = \"../docs\"\n", "corpus escapes the project"},
		{"absolute output", "output = \"/dist\"\n", "output must be project-relative"},
		{"escaping output", "output = \"../dist\"\n", "output escapes the project"},
		{"path name", "name = \"docs/site\"\n", "name must be a plain project name"},
		{"dot name", "name = \".\"\n", "name must be a plain project name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadConfig(t, tc.toml); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("load error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestConfiguredRenderAndLandingPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "poolboy.toml"), []byte(`
spec = "0.2"
name = "Acme"
corpus = "docs"
output = "dist"

[[render]]
template = "templates/page.knap"
data = "data/page.json"
output = "generated/page.md"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "landing.toml"), []byte(`
logo = "assets/logo.svg"
site_dir = "site"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if b.Name != "Acme" || b.Output != "dist" || b.Dir != filepath.Join(realpath(t, root), "docs") {
		t.Fatalf("bundle roots/config = name %q output %q dir %q", b.Name, b.Output, b.Dir)
	}
	if len(b.Renders) != 1 {
		t.Fatalf("renders = %#v", b.Renders)
	}
	if got := b.Renders[0]; got.Template != "templates/page.knap" ||
		got.Data != "data/page.json" || got.Output != "generated/page.md" {
		t.Errorf("render = %+v", got)
	}
	if b.Landing.Logo == nil || *b.Landing.Logo != "assets/logo.svg" ||
		b.Landing.SiteDir == nil || *b.Landing.SiteDir != "site" {
		t.Errorf("landing paths = logo %v site_dir %v", b.Landing.Logo, b.Landing.SiteDir)
	}
}

func TestRenderPathValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		render string
		want   string
	}{
		{"empty template", "template = \"\"\ndata = \"data.json\"\noutput = \"out.md\"\n", "render[0].template must not be empty"},
		{"empty data", "template = \"page.knap\"\ndata = \"\"\noutput = \"out.md\"\n", "render[0].data must not be empty"},
		{"empty output", "template = \"page.knap\"\ndata = \"data.json\"\noutput = \"\"\n", "render[0].output must not be empty"},
		{"template dot", "template = \".\"\ndata = \"data.json\"\noutput = \"out.md\"\n", "paths must name files"},
		{"data dot", "template = \"page.knap\"\ndata = \".\"\noutput = \"out.md\"\n", "paths must name files"},
		{"output dot", "template = \"page.knap\"\ndata = \"data.json\"\noutput = \".\"\n", "paths must name files"},
		{"absolute template", "template = \"/page.knap\"\ndata = \"data.json\"\noutput = \"out.md\"\n", "render[0].template must be project-relative"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadConfig(t, "spec = \"0.2\"\n[[render]]\n"+tc.render)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("load error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestOutputAndCorpusTypeSafety(t *testing.T) {
	t.Run("output file", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "poolboy.toml"), []byte("spec = \"0.2\"\noutput = \"dist\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "dist"), []byte("not a directory"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Discover(root); err == nil || !strings.Contains(err.Error(), "output is not a directory") {
			t.Fatalf("output file error = %v", err)
		}
	})
	t.Run("corpus file", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "poolboy.toml"), []byte("spec = \"0.2\"\ncorpus = \"docs\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "docs"), []byte("not a directory"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Discover(root); err == nil || !strings.Contains(err.Error(), "corpus is not a directory") {
			t.Fatalf("corpus file error = %v", err)
		}
	})
}

func TestSymlinkedConfiguredPathsRejected(t *testing.T) {
	t.Run("corpus", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "docs")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := os.WriteFile(filepath.Join(root, "poolboy.toml"), []byte("spec = \"0.2\"\ncorpus = \"docs\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Discover(root); err == nil || !strings.Contains(err.Error(), "corpus must not contain symlink") {
			t.Fatalf("corpus symlink error = %v", err)
		}
	})
	t.Run("output", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "dist")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := os.WriteFile(filepath.Join(root, "poolboy.toml"), []byte("spec = \"0.2\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Discover(root); err == nil || !strings.Contains(err.Error(), "output must not contain symlink") {
			t.Fatalf("output symlink error = %v", err)
		}
	})
}

func TestLandingConfigError(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "poolboy.toml"), []byte("spec = \"0.2\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "landing.toml"), []byte("title = [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Discover(root); err == nil || !strings.Contains(err.Error(), "landing.toml:") {
		t.Fatalf("landing parse error = %v", err)
	}
}

func TestResolveResourceAbsoluteAndQuoted(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	doc := filepath.Join(root, "docs", "note.md")
	absolute := filepath.Join(root, "src", "main.go")
	for _, raw := range []string{absolute, root} {
		got, err := ResolveResourcePath(root, doc, raw)
		if err != nil {
			t.Fatalf("ResolveResourcePath(%q): %v", raw, err)
		}
		if got != filepath.Clean(raw) {
			t.Errorf("ResolveResourcePath(%q) = %q, want %q", raw, got, filepath.Clean(raw))
		}
	}
}

func TestNormalizeResourceQuotes(t *testing.T) {
	if got := NormalizeResource(`  "../internal\build.go"  `); got != "../internal/build.go" {
		t.Errorf("NormalizeResource quoted = %q", got)
	}
	if got := NormalizeResource(` 'docs/index.md' `); got != "docs/index.md" {
		t.Errorf("NormalizeResource single-quoted = %q", got)
	}
}

func writeTOML(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "poolboy.toml"), []byte("spec=\"0.1\"\ntypes=[\"note\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustDiscover(t *testing.T, dir string) *Bundle {
	t.Helper()
	p, err := Discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func realpath(t *testing.T, p string) string {
	t.Helper()
	r, _ := filepath.EvalSymlinks(p)
	return r
}

func TestDiscoverRequiresCorpus(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "poolboy.toml"), []byte("spec = \"0.2\"\ncorpus = \"docs\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Discover(root); err == nil || !strings.Contains(err.Error(), "corpus directory does not exist") {
		t.Fatalf("Discover missing corpus error = %v", err)
	}
}

func TestLandingPathValidation(t *testing.T) {
	for _, tc := range []struct {
		name, landing, want string
	}{
		{"absolute logo", `logo = "/logo.svg"` + "\n", "landing.logo must be project-relative"},
		{"escaping site directory", `site_dir = "../site"` + "\n", "landing.site_dir escapes the project"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "poolboy.toml"), []byte("spec = \"0.2\"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "landing.toml"), []byte(tc.landing), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Discover(root); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Discover error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRelativePathRejectsUnsafeSpelling(t *testing.T) {
	for _, value := range []string{"a\x00b", `\\server\share`} {
		if _, err := relativePath("path", value); err == nil || !strings.Contains(err.Error(), "must be project-relative") {
			t.Errorf("relativePath(%q) error = %v", value, err)
		}
	}
}

func TestDefaultTypeForPrecedence(t *testing.T) {
	b := &Bundle{DefaultType: "page", FolderTypes: map[string]string{"writing": "essay", "writing/notes": "note"}}
	for path, want := range map[string]string{
		"/a.md": "page", "/writing/a.md": "essay", "/writing/x/a.md": "essay",
		"/writing/notes/a.md": "note", "/other/a.md": "page",
	} {
		if got := b.DefaultTypeFor(path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if got := (&Bundle{}).DefaultTypeFor("/a.md"); got != "" {
		t.Errorf("no default = %q", got)
	}
}

func TestOutputModeValidation(t *testing.T) {
	load := func(extra string) error {
		dir := t.TempDir()
		cfg := "spec = \"0.2\"\n" + extra
		if err := os.WriteFile(filepath.Join(dir, "poolboy.toml"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Discover(dir)
		return err
	}
	for name, tc := range map[string]struct {
		toml    string
		wantErr bool
	}{
		"corpus":            {"output_mode = \"corpus\"\n", false},
		"corpus with llms":  {"output_mode = \"corpus\"\nllms_name = \"corpus-llms.txt\"\n", false},
		"unknown mode":      {"output_mode = \"bogus\"\n", true},
		"llms without mode": {"llms_name = \"corpus-llms.txt\"\n", true},
		"llms is root":      {"output_mode = \"corpus\"\nllms_name = \"llms.txt\"\n", true},
		"llms in subfolder": {"output_mode = \"corpus\"\nllms_name = \"a/b.txt\"\n", true},
		"llms markdown":     {"output_mode = \"corpus\"\nllms_name = \"x.md\"\n", true},
	} {
		if err := load(tc.toml); (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", name, err, tc.wantErr)
		}
	}
}

func TestFolderTypesValidation(t *testing.T) {
	load := func(extra string) (*Bundle, error) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "poolboy.toml"), []byte("spec = \"0.2\"\n"+extra), 0o644); err != nil {
			t.Fatal(err)
		}
		return Discover(dir)
	}
	b, err := load("default_type = \" page \"\n[folder_types]\n\"./writing/\" = \" essay \"\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := b.DefaultTypeFor("/writing/a.md"); got != "essay" {
		t.Errorf("normalized folder key/type = %q", got)
	}
	if got := b.DefaultTypeFor("/a.md"); got != "page" {
		t.Errorf("trimmed default = %q", got)
	}
	for name, extra := range map[string]string{
		"escaping folder": "[folder_types]\n\"../x\" = \"a\"\n",
		"absolute folder": "[folder_types]\n\"/x\" = \"a\"\n",
		"blank type":      "[folder_types]\nwriting = \" \"\n",
	} {
		if _, err := load(extra); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestIgnoreDraftsLoads(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "poolboy.toml"), []byte("spec = \"0.2\"\nignore_drafts = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := Discover(dir)
	if err != nil || !b.IgnoreDrafts || len(b.Unknown) != 0 {
		t.Fatalf("b=%+v err=%v", b, err)
	}
}
