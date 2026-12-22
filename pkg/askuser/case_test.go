package askuser

import (
	"encoding/json"
	"strings"
	"testing"
)

func caseParams(t *testing.T, question string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(`{"questions":[`+question+`]}`), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestParseCasesReadsAWholeCase(t *testing.T) {
	qs, err := ParseCases(caseParams(t, `{"question":"Which maps?","context":"The bill triples.","options":["Move","Stay"],"case":{
		"facts":[{"text":"640 a month","source":"bill.csv"}],
		"consequences":["45 a month","480 a month"],"recommended":"Move","why":"Cheaper","if_no_answer":"It renews",
		"material":[{"kind":"images","title":"Screens","images":[{"path":"a.png","name":"1"}]},
			{"kind":"page","title":"Costs","path":"c.html"},
			{"kind":"comparison","title":"Side by side","columns":["Move","Stay"],"rows":[{"label":"Cost","values":["45","480"],"better":"Move"}]}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	c := qs[0].Case
	if c == nil || len(c.Facts) != 1 || c.Recommended != "Move" || len(c.Material) != 3 || c.Material[0].Images[0].Path != "a.png" {
		t.Fatalf("case = %+v", c)
	}
	// The requested path is never part of what is stored or shown.
	if b, _ := json.Marshal(qs); strings.Contains(string(b), "a.png") || strings.Contains(string(b), "c.html") {
		t.Fatalf("a path leaked into %s", b)
	}
}

func TestParseCasesWithoutACaseIsAPlainQuestion(t *testing.T) {
	for _, q := range []string{`{"question":"Ship?"}`, `{"question":"Ship?","case":null}`, `{"question":"Ship?","case":{}}`, `{"question":"Ship?","case":{"facts":[],"why":""}}`} {
		qs, err := ParseCases(caseParams(t, q))
		if err != nil || qs[0].Case != nil {
			t.Fatalf("%s: %+v, %v", q, qs, err)
		}
		if b, _ := json.Marshal(qs[0]); string(b) != `{"question":"Ship?"}` {
			t.Fatalf("%s is stored as %s", q, b)
		}
	}
	// The blocking tool has no cases: it reads the same call as a plain question.
	qs, err := ParseQuestions(caseParams(t, `{"question":"Ship?","case":{"why":1}}`))
	if err != nil || qs[0].Case != nil {
		t.Fatalf("blocking: %+v, %v", qs, err)
	}
}

func TestParseCasesTrimsTheOptionsItRecommendsFrom(t *testing.T) {
	qs, err := ParseCases(caseParams(t, `{"question":"?","options":[" Move ","Stay\n"],"case":{"recommended":"Move"}}`))
	if err != nil || qs[0].Options[0] != "Move" || qs[0].Options[1] != "Stay" || qs[0].Case.Recommended != "Move" {
		t.Fatalf("%+v, %v", qs, err)
	}
	// Without a case the options are what they always were.
	qs, err = ParseCases(caseParams(t, `{"question":"?","options":[" Move "," Move "]}`))
	if err != nil || len(qs[0].Options) != 2 || qs[0].Options[0] != " Move " {
		t.Fatalf("plain: %+v, %v", qs, err)
	}
}

func TestParseCasesRefusals(t *testing.T) {
	for want, q := range map[string]string{
		"exact text":       `{"question":"?","options":["a","b"],"case":{"recommended":"c"}}`,
		"per option":       `{"question":"?","options":["a","b"],"case":{"consequences":["x"]}}`,
		"one choice":       `{"question":"?","options":["a","b"],"multiple":true,"case":{"recommended":"a"}}`,
		"only question":    `{"question":"?","options":["a"],"case":{"recommended":"a"}},{"question":"?"}`,
		"kind must be":     `{"question":"?","case":{"material":[{"kind":"video","title":"t"}]}}`,
		"needs a title":    `{"question":"?","case":{"material":[{"kind":"page","path":"p.html"}]}}`,
		"value per column": `{"question":"?","case":{"material":[{"kind":"comparison","title":"t","columns":["a","b"],"rows":[{"label":"l","values":["1"]}]}]}}`,
		"text of a column": `{"question":"?","case":{"material":[{"kind":"comparison","title":"t","columns":["a","b"],"rows":[{"label":"l","values":["1","2"],"better":"z"}]}]}}`,
		"must be a list":   `{"question":"?","case":{"facts":"x"}}`,
		"too long":         `{"question":"?","case":{"if_no_answer":"` + strings.Repeat("x", MaxCaseText+1) + `"}}`,
		"which option you": `{"question":"?","options":["a"],"case":{"why":"because"}}`,
		`case has no field "recommendation": its fields are facts, consequences, recommended`: `{"question":"?","options":["a"],"case":{"why":"x","recommendation":"a"}}`,
		`case has no field "evidence"`:                    `{"question":"?","case":{"evidence":["x"]}}`,
		"each fact needs text":                            `{"question":"?","case":{"facts":[{"source":"bill.csv"}]}}`,
		`a fact has no field "fact": its fields are text`: `{"question":"?","case":{"facts":[{"fact":"640 a month"}]}}`,
		`a material has no field "url"`:                   `{"question":"?","case":{"material":[{"kind":"page","title":"t","url":"x"}]}}`,
		`an image has no field "file"`:                    `{"question":"?","case":{"material":[{"kind":"images","title":"t","images":[{"file":"x"}]}]}}`,
		`a row has no field "name"`:                       `{"question":"?","case":{"material":[{"kind":"comparison","title":"t","columns":["a","b"],"rows":[{"name":"l","values":["1","2"]}]}]}}`,
		"must be an object":                               `{"question":"?","options":["a"],"case":"{\"why\":\"x\"}"}`,
		"the same text":                                   `{"question":"?","options":["a"," a "],"case":{"recommended":"a"}}`,
		"at most 8 options":                               `{"question":"?","options":["1","2","3","4","5","6","7","8","9"],"case":{"recommended":"1"}}`,
	} {
		if _, err := ParseCases(caseParams(t, q)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", q[:min(len(q), 90)], err, want)
		}
	}
}
