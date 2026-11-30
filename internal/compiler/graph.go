package compiler

import (
	"encoding/json"
	"fmt"
	"net/url"
	pathpkg "path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/grosspoetrysystems/poolboy/bundle"
	"github.com/grosspoetrysystems/poolboy/index"
	"github.com/grosspoetrysystems/poolboy/parse"
	"gopkg.in/yaml.v3"
)

type graph struct {
	Version            string                   `json:"version"`
	Root               string                   `json:"root"`
	Base               string                   `json:"base"`
	LLMS               graphArtifact            `json:"llms"`
	Files              map[string]graphFile     `json:"files"`
	Nav                map[string]graphNav      `json:"nav,omitempty"`
	Artifacts          map[string]graphArtifact `json:"artifacts,omitempty"`
	ExternalReferences []graphExternalReference `json:"external_references,omitempty"`
}

type graphExternalReference struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Root   string `json:"root"`
	From   string `json:"from"`
	Line   int    `json:"line"`
	Origin string `json:"origin"`
}

type graphArtifact struct {
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type graphFile struct {
	Title   string           `json:"title,omitempty"`
	Bytes   int              `json:"bytes"`
	SHA256  string           `json:"sha256"`
	Links   []string         `json:"links"`
	Type    string           `json:"type,omitempty"`
	Sources []map[string]any `json:"sources,omitempty"`
}

// graphNav is derived traversal, kept out of graphFile so document identity
// stays authored content only.
type graphNav struct {
	Prev      string   `json:"prev,omitempty"`
	Next      string   `json:"next,omitempty"`
	Backlinks []string `json:"backlinks,omitempty"`
}

var (
	referenceLink = regexp.MustCompile(`\]\s*\[[^\]]*\]`)
	referenceDef  = regexp.MustCompile(`(?m)^\s{0,3}\[[^\]]+\]:\s*\S+`)
	htmlHref      = regexp.MustCompile(`(?i)<\s*a\b[^>]*\bhref\s*=`)
)

// buildGraph takes the reading order the caller already derived, so the
// sequence in llms.txt and the sequence in nav are the same list by
// construction — graph.llms hashes those exact llms.txt bytes.
func buildGraph(idx *index.Index, docs map[string]document, artifacts map[string][]byte, llms []byte, order []navDoc, base string, references ...graphExternalReference) ([]byte, error) {
	if _, ok := docs["/index.md"]; !ok {
		return nil, fmt.Errorf("corpus is missing required root /index.md")
	}
	if err := validateIndex(idx); err != nil {
		return nil, err
	}
	files := make(map[string]graphFile, len(docs))
	entries := append([]*index.Entry(nil), idx.Entries...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	for _, entry := range entries {
		doc, ok := docs[entry.Path]
		if !ok {
			return nil, fmt.Errorf("indexed document missing from candidate corpus: %s", entry.Path)
		}
		links := make([]string, 0, len(entry.Links))
		seen := map[string]bool{}
		for _, link := range entry.Links {
			if link.Target == "" || seen[link.Target] {
				continue
			}
			seen[link.Target] = true
			links = append(links, link.Target)
		}
		sort.Strings(links)
		file := graphFile{
			Title:  entry.Field("title"),
			Bytes:  len(doc.data),
			SHA256: hashBytes(doc.data),
			Links:  links,
			Type:   entry.Type,
		}
		file.Sources = sourcesFromMarkdown(doc.data)
		files[entry.Path] = file
	}
	if len(files) != len(docs) {
		return nil, fmt.Errorf("indexed/candidate document set mismatch: indexed %d, candidate %d", len(files), len(docs))
	}
	for path := range docs {
		if _, ok := files[path]; !ok {
			return nil, fmt.Errorf("candidate document missing from index: %s", path)
		}
	}
	artifactManifest := make(map[string]graphArtifact, len(artifacts))
	for path, data := range artifacts {
		if _, err := publicationArtifactPath(path); err != nil {
			return nil, err
		}
		if len(data) > maxOutputBytes && path != "corpus.zip" {
			return nil, fmt.Errorf("artifact exceeds %d bytes: %s", maxOutputBytes, path)
		}
		if path == "corpus.zip" && int64(len(data)) > maxCorpusBytes {
			return nil, fmt.Errorf("artifact exceeds %d bytes: %s", maxCorpusBytes, path)
		}
		artifactManifest[path] = graphArtifact{Bytes: len(data), SHA256: hashBytes(data)}
	}
	sequence := make([]string, 0, len(order))
	for _, doc := range order {
		if _, ok := files[doc.Path]; ok {
			sequence = append(sequence, doc.Path)
		}
	}
	nav := navigation(files, sequence)
	external := append([]graphExternalReference(nil), references...)
	sort.SliceStable(external, func(i, j int) bool {
		if external[i].From != external[j].From {
			return external[i].From < external[j].From
		}
		if external[i].Line != external[j].Line {
			return external[i].Line < external[j].Line
		}
		if external[i].URL != external[j].URL {
			return external[i].URL < external[j].URL
		}
		return external[i].Origin < external[j].Origin
	})
	if err := validateExternalReferences(external); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(graph{Version: "0", Root: "/index.md", Base: base, LLMS: llmsArtifact(llms), Files: files, Nav: nav, Artifacts: artifactManifest, ExternalReferences: external}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode graph: %w", err)
	}
	if len(data)+1 > maxPublicationManifestBytes {
		return nil, fmt.Errorf("graph exceeds %d-byte limit", maxPublicationManifestBytes)
	}
	return append(data, '\n'), nil
}

// navigation derives traversal from what the corpus already states: backlinks
// invert the authored links, and prev/next follow the sequence the root index
// links. Nothing is inferred — a document the index never links has no
// position, and derived edges stay out of the authored identity map.
func navigation(files map[string]graphFile, sequence []string) map[string]graphNav {
	nav := map[string]graphNav{}
	for path, file := range files {
		for _, link := range file.Links {
			target := linkPath(link)
			if target == path {
				continue
			}
			if _, ok := files[target]; !ok {
				continue
			}
			entry := nav[target]
			entry.Backlinks = append(entry.Backlinks, path)
			nav[target] = entry
		}
	}
	for target, entry := range nav {
		sort.Strings(entry.Backlinks)
		entry.Backlinks = slices.Compact(entry.Backlinks)
		nav[target] = entry
	}
	for i, path := range sequence {
		entry := nav[path]
		if i > 0 {
			entry.Prev = sequence[i-1]
		}
		if i < len(sequence)-1 {
			entry.Next = sequence[i+1]
		}
		nav[path] = entry
	}
	return nav
}

// navDoc is one step of the authored reading order.
type navDoc struct {
	Path        string
	Title       string
	Description string
}

// readingOrder is the order the root index links documents: the authored
// reading order, and the only sequence Poolboy claims. A document the index
// never links has no position.
func readingOrder(idx *index.Index) []navDoc {
	titles := make(map[string]string, len(idx.Entries))
	descriptions := make(map[string]string, len(idx.Entries))
	var root *index.Entry
	for _, entry := range idx.Entries {
		titles[entry.Path] = entry.Field("title")
		descriptions[entry.Path] = entry.Field("description")
		if entry.Path == "/index.md" {
			root = entry
		}
	}
	if root == nil {
		return nil
	}
	order := make([]navDoc, 0, len(root.Links))
	seen := map[string]bool{"/index.md": true}
	for _, link := range root.Links {
		target := linkPath(link.Target)
		if seen[target] || !idx.FileExists(target) {
			continue
		}
		seen[target] = true
		order = append(order, navDoc{Path: target, Title: titles[target], Description: descriptions[target]})
	}
	return order
}

func linkPath(target string) string {
	if hash := strings.IndexByte(target, '#'); hash >= 0 {
		return target[:hash]
	}
	return target
}

func validateIndex(idx *index.Index) error {
	if idx == nil {
		return fmt.Errorf("build: missing document index")
	}
	for _, entry := range idx.Entries {
		body, err := entry.Body()
		if err != nil {
			return fmt.Errorf("read %s: %w", entry.Path, err)
		}
		if err := rejectUnsupportedLinks(entry.Path, body); err != nil {
			return err
		}
		set := parse.Links(body)
		if len(set.Absolute) != 0 {
			return fmt.Errorf("root-relative authored links are not portable: %s", entry.Path)
		}
		for _, link := range set.Relative {
			if err := validateRawInternalTarget(entry.Path, link.Target); err != nil {
				return err
			}
			target, outside := idx.ResolveLink(entry.Path, link.Target)
			if outside {
				return fmt.Errorf("link escapes corpus: %s -> %s", entry.Path, link.Target)
			}
			targetPath := target
			if hash := strings.IndexByte(targetPath, '#'); hash >= 0 {
				targetPath = targetPath[:hash]
			}
			if !idx.FileExists(targetPath) {
				return fmt.Errorf("broken link: %s -> %s", entry.Path, link.Target)
			}
		}
		for _, link := range set.SelfAnchors {
			if err := validateFragment(entry.Path, link.Target); err != nil {
				return err
			}
		}
		for _, link := range set.External {
			if err := validateExternalURL(entry.Path, link.Target); err != nil {
				return err
			}
		}
	}
	for _, issue := range idx.Check() {
		if issue.Level != "warning" {
			continue
		}
		if strings.Contains(issue.Msg, "broken link ->") ||
			strings.Contains(issue.Msg, "link anchor not found ->") ||
			strings.Contains(issue.Msg, "out-of-bundle link ->") {
			return fmt.Errorf("invalid link in %s: %s", issue.Entry, issue.Msg)
		}
	}
	return nil
}

func rejectUnsupportedLinks(path, body string) error {
	body = parse.WithoutCode(body)
	if referenceDef.MatchString(body) || hasReferenceLink(body) {
		return fmt.Errorf("unsupported reference-style Markdown link in %s", path)
	}
	if htmlHref.MatchString(body) {
		return fmt.Errorf("unsupported HTML href link in %s", path)
	}
	// Wikilinks are recognized by the imported index for maintenance, but they
	// are not portable Markdown and would otherwise be silently absent from the
	// standard-link graph.
	if strings.Contains(body, "[[") || strings.Contains(body, "]]") {
		return fmt.Errorf("unsupported wikilink construct in %s", path)
	}
	return nil
}

func hasReferenceLink(body string) bool {
	for _, match := range referenceLink.FindAllStringIndex(body, -1) {
		if match[1] < len(body) && body[match[1]] == '(' {
			continue
		}
		return true
	}
	return false
}

func validateRawInternalTarget(fromPath, target string) error {
	pathPart, _, _ := strings.Cut(target, "#")
	if pathPart == "" {
		return nil
	}
	if strings.Contains(pathPart, "\\") || strings.IndexByte(pathPart, 0) >= 0 {
		return fmt.Errorf("unsafe link target in %s: %q", fromPath, target)
	}
	decoded, err := url.PathUnescape(pathPart)
	if err != nil {
		return fmt.Errorf("invalid escaped link target in %s: %q", fromPath, target)
	}
	if strings.HasPrefix(decoded, "/") {
		return fmt.Errorf("root-relative authored link in %s: %q", fromPath, target)
	}
	depth := strings.Count(strings.Trim(strings.TrimSuffix(fromPath, "/"), "/"), "/")
	for _, part := range strings.Split(decoded, "/") {
		switch part {
		case "", ".":
		case "..":
			if depth == 0 {
				return fmt.Errorf("link traversal escapes corpus in %s: %q", fromPath, target)
			}
			depth--
		default:
			depth++
		}
	}
	return nil
}

func validateFragment(path, target string) error {
	_, fragment, _ := strings.Cut(target, "#")
	if fragment == "" {
		return nil
	}
	if !utf8.ValidString(fragment) || strings.ContainsAny(fragment, "\r\n") {
		return fmt.Errorf("invalid link fragment in %s: %q", path, target)
	}
	return nil
}

func validateExternalURL(path, target string) error {
	scheme := strings.ToLower(strings.TrimSuffix(strings.SplitN(target, ":", 2)[0], ":"))
	switch scheme {
	case "javascript", "data", "file", "vbscript", "about", "blob":
		return fmt.Errorf("executable or local URL scheme %q is forbidden in %s", scheme, path)
	}
	return nil
}

func sourcesFromMarkdown(data []byte) []map[string]any {
	block := frontmatterBlock(string(data))
	if block == "" {
		return nil
	}
	var root map[string]any
	if err := yaml.Unmarshal([]byte(block), &root); err != nil {
		return nil
	}
	raw, ok := root["sources"]
	if !ok {
		return nil
	}
	values, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(values))
	for _, value := range values {
		item, ok := value.(map[string]any)
		if !ok {
			continue
		}
		clean := map[string]any{}
		for key, value := range item {
			switch value.(type) {
			case string, bool, int, int64, float64, []any, map[string]any:
				clean[key] = value
			}
		}
		if len(clean) > 0 {
			out = append(out, clean)
		}
	}
	return out
}

func frontmatterBlock(content string) string {
	content = strings.TrimPrefix(content, "\ufeff")
	if !strings.HasPrefix(content, "---") {
		return ""
	}
	lineEnd := strings.IndexByte(content, '\n')
	if lineEnd < 0 {
		return ""
	}
	rest := content[lineEnd+1:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return ""
	}
	return rest[:end]
}

// llmsIntro picks the corpus summary for llms.txt: the configured description,
// else the lead paragraph of the root index.md, else "" (the caller falls back
// to a generic line).
func llmsIntro(configured string, idx *index.Index) string {
	if text := collapseSpace(configured); text != "" {
		return text
	}
	for _, entry := range idx.Entries {
		if entry.Path != "/index.md" {
			continue
		}
		body, err := entry.Body()
		if err != nil {
			return ""
		}
		return leadParagraph(body)
	}
	return ""
}

// leadParagraph returns the first plain paragraph after the heading, or "" if
// the body goes straight to a list, table, quote, code, or another heading.
func leadParagraph(body string) string {
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if len(lines) > 0 {
				break
			}
			continue
		}
		if len(lines) == 0 && strings.HasPrefix(trimmed, "# ") {
			continue
		}
		if strings.ContainsAny(trimmed[:1], "-*+>|#`<[0123456789") && len(lines) == 0 {
			return ""
		}
		lines = append(lines, trimmed)
	}
	return collapseSpace(strings.Join(lines, " "))
}

func collapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

func renderLLMS(name, intro string, order []navDoc, references ...graphExternalReference) []byte {
	clean := strings.NewReplacer("\r", " ", "\n", " ")
	name = clean.Replace(strings.TrimSpace(name))
	if name == "" {
		name = "Poolboy corpus"
	}
	var out strings.Builder
	if intro = collapseSpace(intro); intro == "" {
		intro = "Agent-native documentation corpus for " + name + "."
	}
	fmt.Fprintf(&out, "# %s\n\n%s\n\n- [Start](index.md)\n- [Manifest](graph.json)\n", name, intro)
	if len(order) > 0 {
		out.WriteString("\n## Reading order\n\n")
		for _, doc := range order {
			target := strings.TrimPrefix(doc.Path, "/")
			label := linkLabel(clean.Replace(strings.TrimSpace(doc.Title)))
			if label == "" {
				label = linkLabel(target)
			}
			fmt.Fprintf(&out, "- [%s](%s)", label, linkTarget(target))
			if description := collapseSpace(doc.Description); description != "" {
				fmt.Fprintf(&out, ": %s", description)
			}
			out.WriteString("\n")
		}
	}
	if len(references) > 0 {
		external := append([]graphExternalReference(nil), references...)
		sort.SliceStable(external, func(i, j int) bool {
			if external[i].From != external[j].From {
				return external[i].From < external[j].From
			}
			if external[i].Line != external[j].Line {
				return external[i].Line < external[j].Line
			}
			return external[i].URL < external[j].URL
		})
		out.WriteString("\n## External references\n\n")
		for _, reference := range external {
			fmt.Fprintf(&out, "- [External publication](<%s>) (graph: <%s>, sha256: `%s`)\n", externalLLMSTarget(reference.URL), reference.URL, reference.SHA256)
		}
	}
	return []byte(out.String())
}

func externalLLMSTarget(graphURL string) string {
	u, err := url.Parse(graphURL)
	if err != nil {
		return graphURL
	}
	u.RawQuery = ""
	u.Fragment = ""
	dir := pathpkg.Dir(u.Path)
	if dir == "/" || dir == "." {
		u.Path = "/llms.txt"
	} else {
		u.Path = dir + "/llms.txt"
	}
	return u.String()
}

// linkLabel escapes the characters that would end a Markdown link label early.
// An authored title is prose and may contain anything.
var labelEscaper = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`)

func linkLabel(title string) string { return labelEscaper.Replace(title) }

// linkTarget percent-encodes a corpus path so spaces and parentheses — both
// legal in filenames, both link-breaking — survive as one destination.
func linkTarget(path string) string {
	escaped := (&url.URL{Path: path}).EscapedPath()
	return strings.NewReplacer("(", "%28", ")", "%29").Replace(escaped)
}

func stageIndex(b *bundle.Bundle, stage string) (*index.Index, error) {
	copyBundle := *b
	copyBundle.Dir = stage
	return index.Build(&copyBundle)
}

// graphBase is the URL prefix every graph path hangs off. With a configured
// base_url it is that URL's path ("/corpus/"); otherwise "./", meaning the
// directory that serves graph.json. Paths in the graph stay corpus-rooted
// ("/writing/essay.md") and must be resolved against this base, never against
// the site origin.
func graphBase(baseURL string) string {
	if baseURL == "" {
		return "./"
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return "./"
	}
	return strings.TrimRight(u.EscapedPath(), "/") + "/"
}

// llmsArtifact digests llms.txt; a corpus-only build has none and records the
// empty entry, which ownership checks already accept.
func llmsArtifact(llms []byte) graphArtifact {
	if llms == nil {
		return graphArtifact{}
	}
	return graphArtifact{Bytes: len(llms), SHA256: hashBytes(llms)}
}
