package askuser

import (
	"fmt"
	"slices"
	"strings"
)

// Case is what turns a question into a decision the user can take without
// having read the conversation: what was checked, what follows from each
// option, what the agent would do and why, and the material to look at. What
// is happening is the question's own Context, so a client that does not know
// cases still shows a complete question.
//
// Everything is optional, and the answer is the same as for any question: the
// text of the chosen option, or the user's own words.
type Case struct {
	Facts []Fact `json:"facts,omitempty"`
	// Consequences has one entry per option, in the options' order.
	Consequences []string `json:"consequences,omitempty"`
	// Recommended is the exact text of one option; Why is the reason.
	Recommended string     `json:"recommended,omitempty"`
	Why         string     `json:"why,omitempty"`
	IfNoAnswer  string     `json:"if_no_answer,omitempty"`
	Material    []Material `json:"material,omitempty"`
}

// Fact is something the agent checked and where it is.
type Fact struct {
	Text   string `json:"text"`
	Source string `json:"source,omitempty"`
}

// Kinds of Material.
const (
	MaterialImages     = "images"
	MaterialPage       = "page"
	MaterialComparison = "comparison"
)

// Material is something to look at while deciding. A file's Path is only the
// request: what is stored and shown is the copy at URL, taken when the
// question was asked.
type Material struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Note  string `json:"note,omitempty"`
	// images
	Images []Image `json:"images,omitempty"`
	// page: one self-contained HTML document
	Path string `json:"-"`
	URL  string `json:"url,omitempty"`
	// comparison
	Columns []string `json:"columns,omitempty"`
	Rows    []Row    `json:"rows,omitempty"`
}

// Image is one picture of a MaterialImages.
type Image struct {
	Path    string `json:"-"`
	URL     string `json:"url,omitempty"`
	Name    string `json:"name,omitempty"`
	Caption string `json:"caption,omitempty"`
}

// Row is one criterion of a comparison: a value per column, and the column
// that does better on it, if one does.
type Row struct {
	Label  string   `json:"label"`
	Values []string `json:"values"`
	Better string   `json:"better,omitempty"`
}

// Limits of a case. It is read on a phone: past these it is a report.
const (
	MaxCaseOptions  = 8
	MaxCaseFacts    = 12
	MaxCaseText     = 1000 // each prose field, in bytes
	MaxCaseLabel    = 300  // titles, names, sources, table cells
	MaxCaseMaterial = 6
	MaxCaseImages   = 12
	MaxCasePages    = 4
	MaxCaseColumns  = 3
	MaxCaseRows     = 16
)

// ParseCases is ParseQuestions for a tool whose questions may carry a case.
func ParseCases(params map[string]any) ([]Question, error) {
	questions, err := parseQuestions(params)
	if err != nil {
		return nil, err
	}
	raw, _ := params["questions"].([]any)
	for i := range questions {
		m, _ := raw[i].(map[string]any)
		c, ok := m["case"].(map[string]any)
		if !ok {
			if v := m["case"]; v != nil && v != "" {
				return nil, fmt.Errorf("case must be an object, not text: send its fields as JSON")
			}
			continue
		}
		parsed, err := parseCase(c, &questions[i])
		if err != nil {
			return nil, fmt.Errorf("case: %w", err)
		}
		questions[i].Case = parsed
		if parsed != nil && len(questions) > 1 {
			return nil, fmt.Errorf("a case is one decision: post it as the only question of the call")
		}
	}
	return questions, nil
}

// parseCase reads a question's case. The options of one are shown and
// recommended by their text, so they lose the space around it and must differ.
func parseCase(m map[string]any, q *Question) (*Case, error) {
	p := caseParser{}
	p.fields("case", m, "facts", "consequences", "recommended", "why", "if_no_answer", "material")
	c := Case{
		Recommended: p.text(m, "recommended", MaxOptionBytes),
		Why:         p.text(m, "why", MaxCaseText),
		IfNoAnswer:  p.text(m, "if_no_answer", MaxCaseText),
	}
	for _, f := range p.objects(m, "facts", MaxCaseFacts) {
		p.fields("a fact", f, "text", "source")
		fact := Fact{Text: p.text(f, "text", MaxCaseText), Source: p.text(f, "source", MaxCaseLabel)}
		if fact.Text == "" {
			p.fail("each fact needs text: what you checked")
		}
		c.Facts = append(c.Facts, fact)
	}
	c.Consequences = p.strings(m, "consequences", MaxOptions, MaxCaseText)
	for _, item := range p.objects(m, "material", MaxCaseMaterial) {
		c.Material = append(c.Material, p.material(item))
	}
	if p.err != nil {
		return nil, p.err
	}
	var options []string
	for _, o := range q.Options {
		options = append(options, strings.TrimSpace(o))
	}
	images, pages := 0, 0
	for _, mat := range c.Material {
		images += len(mat.Images)
		if mat.Kind == MaterialPage {
			pages++
		}
	}
	switch {
	case c.Recommended == "" && c.Why == "" && c.IfNoAnswer == "" && len(c.Facts)+len(c.Consequences)+len(c.Material) == 0:
		return nil, nil
	case q.Multiple:
		return nil, fmt.Errorf("a case asks for one choice: drop multiple, or ask without a case")
	case len(options) > MaxCaseOptions:
		return nil, fmt.Errorf("at most %d options", MaxCaseOptions)
	case slices.Contains(options, ""):
		return nil, fmt.Errorf("an option is blank")
	case hasRepeated(options):
		return nil, fmt.Errorf("two options have the same text: make each one different")
	case len(c.Consequences) > 0 && len(c.Consequences) != len(q.Options):
		return nil, fmt.Errorf("consequences needs one entry per option, in the same order (%d options, %d consequences)", len(q.Options), len(c.Consequences))
	case c.Recommended != "" && !slices.Contains(options, c.Recommended):
		return nil, fmt.Errorf("recommended must be the exact text of one option: %q is none of them", c.Recommended)
	case c.Why != "" && c.Recommended == "":
		return nil, fmt.Errorf("why explains recommended: say which option you recommend")
	case images > MaxCaseImages:
		return nil, fmt.Errorf("at most %d images", MaxCaseImages)
	case pages > MaxCasePages:
		return nil, fmt.Errorf("at most %d pages", MaxCasePages)
	}
	q.Options = options
	return &c, nil
}

func hasRepeated(list []string) bool {
	for i, s := range list {
		if slices.Contains(list[:i], s) {
			return true
		}
	}
	return false
}

// caseParser reads loosely typed tool arguments and keeps the first error.
type caseParser struct{ err error }

func (p *caseParser) fail(format string, args ...any) {
	if p.err == nil {
		p.err = fmt.Errorf(format, args...)
	}
}

// fields refuses a name it does not know: dropped in silence, the user would
// decide without what it said and the agent would not find out.
func (p *caseParser) fields(what string, m map[string]any, known ...string) {
	var unknown []string
	for key := range m {
		if !slices.Contains(known, key) {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		p.fail("%s has no field %q: its fields are %s", what, unknown[0], strings.Join(known, ", "))
	}
}

func (p *caseParser) clean(key string, v any, limit int) string {
	if v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		p.fail("%s must be text", key)
		return ""
	}
	s = strings.TrimSpace(s)
	if len(s) > limit {
		p.fail("%s is too long, max %d bytes", key, limit)
	}
	return s
}

func (p *caseParser) text(m map[string]any, key string, limit int) string {
	return p.clean(key, m[key], limit)
}

func (p *caseParser) list(m map[string]any, key string, limit int) []any {
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	list, ok := v.([]any)
	if !ok {
		p.fail("%s must be a list", key)
		return nil
	}
	if len(list) > limit {
		p.fail("%s has too many entries, max %d", key, limit)
		return nil
	}
	return list
}

func (p *caseParser) objects(m map[string]any, key string, limit int) []map[string]any {
	var out []map[string]any
	for _, v := range p.list(m, key, limit) {
		o, ok := v.(map[string]any)
		if !ok {
			p.fail("each entry of %s must be an object", key)
			return nil
		}
		out = append(out, o)
	}
	return out
}

func (p *caseParser) strings(m map[string]any, key string, limit, bytes int) []string {
	var out []string
	for _, v := range p.list(m, key, limit) {
		out = append(out, p.clean(key, v, bytes))
	}
	return out
}

func (p *caseParser) material(m map[string]any) Material {
	p.fields("a material", m, "kind", "title", "note", "images", "path", "columns", "rows")
	out := Material{Kind: p.text(m, "kind", MaxCaseLabel), Title: p.text(m, "title", MaxCaseLabel), Note: p.text(m, "note", MaxCaseText)}
	if out.Title == "" {
		p.fail("each material needs a title that says what it is")
	}
	switch out.Kind {
	case MaterialImages:
		for _, i := range p.objects(m, "images", MaxCaseImages) {
			p.fields("an image", i, "path", "name", "caption")
			img := Image{Path: p.text(i, "path", 4096), Name: p.text(i, "name", MaxCaseLabel), Caption: p.text(i, "caption", MaxCaseText)}
			if img.Path == "" {
				p.fail("each image needs a path")
			}
			out.Images = append(out.Images, img)
		}
		if len(out.Images) == 0 {
			p.fail("material %q has no images", out.Title)
		}
	case MaterialPage:
		if out.Path = p.text(m, "path", 4096); out.Path == "" {
			p.fail("page %q needs the path of an HTML file", out.Title)
		}
	case MaterialComparison:
		out.Columns = p.strings(m, "columns", MaxCaseColumns, MaxCaseLabel)
		if len(out.Columns) < 2 {
			p.fail("comparison %q needs 2 or %d columns", out.Title, MaxCaseColumns)
		}
		for _, r := range p.objects(m, "rows", MaxCaseRows) {
			p.fields("a row", r, "label", "values", "better")
			row := Row{Label: p.text(r, "label", MaxCaseLabel), Values: p.strings(r, "values", MaxCaseColumns, MaxCaseLabel), Better: p.text(r, "better", MaxCaseLabel)}
			if row.Label == "" || len(row.Values) != len(out.Columns) {
				p.fail("each row of %q needs a label and one value per column", out.Title)
			}
			if row.Better != "" && !slices.Contains(out.Columns, row.Better) {
				p.fail("better must be the exact text of a column: %q is none of them", row.Better)
			}
			out.Rows = append(out.Rows, row)
		}
		if len(out.Rows) == 0 {
			p.fail("comparison %q has no rows", out.Title)
		}
	default:
		p.fail("material kind must be images, page or comparison")
	}
	return out
}
