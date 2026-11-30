package compiler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/grosspoetrysystems/poolboy/parse"
)

// Corpus-only publication writes just the corpus files (Markdown documents,
// corpus.zip, graph.json and an optional llms file) into a directory that may
// hold other files, such as a host site's public folder. It never replaces the
// directory. Ownership is the previous graph.json: Poolboy may rewrite or
// delete a file only when graph.json lists it and its bytes still match;
// it refuses to create or change any other file.

// corpusPlan is the read-only result of checking an output directory against
// the files a build wants to publish.
type corpusPlan struct {
	output string
	want   map[string][]byte // slash-relative path -> bytes
	stale  []string          // previously owned paths no longer published
}

func occupied(output string, format string, args ...any) error {
	return &PublicationError{Code: "OUTPUT_OCCUPIED", Path: output, Err: fmt.Errorf(format, args...)}
}

// planCorpusPublication refuses anything Poolboy does not own, without
// touching the directory.
func planCorpusPublication(output string, want map[string][]byte) (*corpusPlan, error) {
	owned, err := readCorpusOwnership(output)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(want))
	for rel := range want {
		paths = append(paths, rel)
	}
	sort.Strings(paths)
	for _, rel := range paths {
		if err := checkCorpusTarget(output, rel, owned); err != nil {
			return nil, err
		}
	}
	plan := &corpusPlan{output: output, want: want}
	for rel := range owned {
		if _, ok := want[rel]; !ok {
			plan.stale = append(plan.stale, rel)
		}
	}
	sort.Strings(plan.stale)
	return plan, nil
}

// readCorpusOwnership returns the files the existing graph.json owns, each
// verified to still hold the recorded bytes. A directory with no graph.json
// owns nothing; a graph.json that is not Poolboy's is refused because
// publishing would overwrite it.
func readCorpusOwnership(output string) (map[string]bool, error) {
	graphPath := filepath.Join(output, "graph.json")
	if _, err := os.Lstat(graphPath); os.IsNotExist(err) {
		return map[string]bool{}, nil
	} else if err != nil {
		return nil, occupied(output, "inspect graph.json: %v", err)
	}
	data, err := readBoundedRegular(graphPath, maxPublicationManifestBytes, "publication graph")
	if err != nil {
		return nil, occupied(output, "existing graph.json is not Poolboy-owned: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var manifest graph
	if err := dec.Decode(&manifest); err != nil {
		return nil, occupied(output, "existing graph.json is not a Poolboy graph: %v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, occupied(output, "existing graph.json has trailing data")
	}
	if manifest.Version != "0" || manifest.Root != "/index.md" || len(manifest.Files) == 0 {
		return nil, occupied(output, "existing graph.json is not a compatible Poolboy graph")
	}
	if len(manifest.Files) > maxCorpusDocuments || len(manifest.Artifacts) > maxLandingFiles {
		return nil, occupied(output, "existing graph.json exceeds publication limits")
	}
	owned := map[string]bool{"graph.json": true}
	check := func(rel string, bytesWant int, sum string, limit int64) error {
		if len(sum) != 64 || bytesWant < 0 || int64(bytesWant) > limit {
			return occupied(output, "existing graph.json has an invalid entry: %s", rel)
		}
		owned[rel] = true
		target := filepath.Join(output, filepath.FromSlash(rel))
		if _, err := os.Lstat(target); os.IsNotExist(err) {
			return nil // already gone; nothing to protect
		}
		current, err := readBoundedRegular(target, limit, "published file")
		if err != nil {
			return occupied(output, "existing graph.json does not own %s: %v", rel, err)
		}
		if len(current) != bytesWant || hashBytes(current) != sum {
			return occupied(output, "existing graph.json does not own %s: bytes changed since it was published", rel)
		}
		return nil
	}
	for graphPath, file := range manifest.Files {
		rel, err := publicationGraphPath(graphPath)
		if err != nil {
			return nil, occupied(output, "existing graph.json: %v", err)
		}
		if err := check(filepath.ToSlash(rel), file.Bytes, file.SHA256, maxMarkdownBytes); err != nil {
			return nil, err
		}
	}
	for artifactPath, file := range manifest.Artifacts {
		rel, err := publicationArtifactPath(artifactPath)
		if err != nil {
			return nil, occupied(output, "existing graph.json: %v", err)
		}
		limit := int64(maxOutputBytes)
		if rel == "corpus.zip" {
			limit = maxCorpusBytes
		}
		if err := check(filepath.ToSlash(rel), file.Bytes, file.SHA256, limit); err != nil {
			return nil, err
		}
	}
	return owned, nil
}

// checkCorpusTarget refuses a target that exists but is not owned, or whose
// parents are symlinks or regular files.
func checkCorpusTarget(output, rel string, owned map[string]bool) error {
	cur := output
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return occupied(output, "inspect %s: %v", rel, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return occupied(output, "refusing to write through symlink: %s", strings.Join(parts[:i+1], "/"))
		}
		last := i == len(parts)-1
		switch {
		case last && fi.IsDir():
			return occupied(output, "refusing to replace directory with a file: %s", rel)
		case last && !owned[rel]:
			return occupied(output, "refusing to overwrite file Poolboy does not own: %s", rel)
		case !last && !fi.IsDir():
			return occupied(output, "refusing to replace file with a directory: %s", strings.Join(parts[:i+1], "/"))
		}
	}
	return nil
}

// corpusWrite undoes a corpus-only publication: restore replaced and deleted
// files, remove created ones and created directories.
type corpusWrite struct {
	output  string
	created []string          // files that did not exist before
	prior   map[string][]byte // replaced or deleted files and their old bytes
	dirs    []string          // directories created, in creation order
	done    bool
}

// apply re-checks ownership, then writes every file via a same-directory
// temporary and rename, graph.json last, then deletes stale owned files. On
// error it rolls back what it did.
func (p *corpusPlan) apply() (*corpusWrite, error) {
	fresh, err := planCorpusPublication(p.output, p.want)
	if err != nil {
		return nil, err
	}
	w := &corpusWrite{output: p.output, prior: map[string][]byte{}}
	fail := func(err error) (*corpusWrite, error) {
		if rbErr := w.restore(); rbErr != nil {
			return nil, errors.Join(err, fmt.Errorf("roll back corpus output: %w", rbErr))
		}
		return nil, err
	}
	if err := w.mkdirAll(p.output); err != nil {
		return fail(err)
	}
	order := make([]string, 0, len(fresh.want))
	for rel := range fresh.want {
		if rel != "graph.json" {
			order = append(order, rel)
		}
	}
	sort.Strings(order)
	order = append(order, "graph.json")
	for _, rel := range order {
		if err := w.write(rel, fresh.want[rel]); err != nil {
			return fail(fmt.Errorf("write %s: %w", rel, err))
		}
	}
	for _, rel := range fresh.stale {
		target := filepath.Join(p.output, filepath.FromSlash(rel))
		// #nosec G304 -- rel came from a verified graph.json entry inside output.
		old, err := os.ReadFile(target)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fail(fmt.Errorf("read stale %s: %w", rel, err))
		}
		w.prior[rel] = old
		if err := os.Remove(target); err != nil {
			return fail(fmt.Errorf("remove stale %s: %w", rel, err))
		}
	}
	return w, nil
}

func (w *corpusWrite) mkdirAll(dir string) error {
	var missing []string
	for cur := dir; ; cur = filepath.Dir(cur) {
		if _, err := os.Lstat(cur); err == nil {
			break
		}
		missing = append(missing, cur)
		if filepath.Dir(cur) == cur {
			break
		}
	}
	for i := len(missing) - 1; i >= 0; i-- {
		// #nosec G301 -- corpus directories intentionally expose static output.
		if err := os.Mkdir(missing[i], 0o755); err != nil {
			return err
		}
		w.dirs = append(w.dirs, missing[i])
	}
	return nil
}

func (w *corpusWrite) write(rel string, data []byte) error {
	target := filepath.Join(w.output, filepath.FromSlash(rel))
	if err := w.mkdirAll(filepath.Dir(target)); err != nil {
		return err
	}
	// #nosec G304 -- target is inside output and checked by planCorpusPublication.
	old, err := os.ReadFile(target)
	switch {
	case err == nil:
		w.prior[rel] = old
	case os.IsNotExist(err):
		w.created = append(w.created, rel)
	default:
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".poolboy-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(name)
		return err
	}
	// #nosec G302 -- published corpus files are world-readable static output.
	if err := os.Chmod(name, 0o644); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, target); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// restore reverses apply. It is safe to call after a partial apply.
func (w *corpusWrite) restore() error {
	if w.done {
		return nil
	}
	var errs []error
	for _, rel := range w.created {
		if err := os.Remove(filepath.Join(w.output, filepath.FromSlash(rel))); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
		}
	}
	for rel, old := range w.prior {
		target := filepath.Join(w.output, filepath.FromSlash(rel))
		// #nosec G301 -- static output
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := os.WriteFile(target, old, 0o644); err != nil { // #nosec G306 -- static output
			errs = append(errs, err)
		}
	}
	for i := len(w.dirs) - 1; i >= 0; i-- {
		_ = os.Remove(w.dirs[i]) // only removes directories that are empty
	}
	w.done = true
	return errors.Join(errs...)
}

// commit prunes directories that deleted stale files left empty.
func (w *corpusWrite) commit() error {
	for rel := range w.prior {
		for dir := filepath.Dir(filepath.Join(w.output, filepath.FromSlash(rel))); dir != w.output && strings.HasPrefix(dir, w.output); dir = filepath.Dir(dir) {
			if err := os.Remove(dir); err != nil {
				break // not empty: other files live here
			}
		}
	}
	w.done = true
	return nil
}

// synthesizeRootIndex builds the root index.md a corpus-mode build publishes
// when the corpus has none: the project name, the configured description, and
// a link to every document in path order, labelled by its title.
var bracketDropper = strings.NewReplacer("[", "", "]", "")

func synthesizeRootIndex(name, description string, docs map[string]document) []byte {
	var out strings.Builder
	out.WriteString("---\nokf_version: \"0.2\"\n---\n# ")
	out.WriteString(collapseSpace(name))
	out.WriteString("\n")
	if description = collapseSpace(description); description != "" {
		out.WriteString("\n" + description + "\n")
	}
	paths := sortedPaths(docs)
	if len(paths) > 0 {
		out.WriteString("\n")
	}
	for _, path := range paths {
		target := strings.TrimPrefix(path, "/")
		fm, _, _ := parse.Frontmatter(string(docs[path].data))
		// Plain-text label: brackets are dropped rather than escaped, so no
		// escaping can form "]]" (rejected as a wikilink).
		label := strings.Trim(bracketDropper.Replace(collapseSpace(parse.String(fm, "title"))), " ")
		if label == "" {
			label = bracketDropper.Replace(strings.TrimPrefix(path, "/"))
		}
		// The corpus link parser takes paths literally (no %-decoding), so a path
		// with spaces or brackets goes in <...>.
		// shortcut: a path with parentheses still breaks the parser; fix parse.Links if a corpus needs one.
		if strings.ContainsAny(target, " []") {
			target = "<" + target + ">"
		}
		fmt.Fprintf(&out, "- [%s](%s)\n", label, target)
	}
	return []byte(out.String())
}
