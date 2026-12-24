package prune

import (
	"strings"
	"testing"
)

func codesOf(is []issue) []string {
	var out []string
	for _, i := range is {
		out = append(out, i.code)
	}
	return out
}

func hasCode(is []issue, code string) bool {
	for _, i := range is {
		if i.code == code {
			return true
		}
	}
	return false
}

func TestStateEchoRonda9(t *testing.T) {
	cases := []struct {
		name, note, adj string
		code            string // "" = accepted
	}{
		{"logo azul", "Logo azul se mantiene", "el logo azul se queda igual", "state_echo"},
		{"decision label", "Decisión: proveedor X como referencia", "proveedor X como referencia", "decision_label"},
		{"presupuesto", "Presupuesto subido a ~48 $", "subimos presupuesto a 48 $", "state_echo"},
		{"revisiones", "Revisiones externas cerradas", "damos por cerradas las revisiones externas", "state_echo"},
		{"code file exempt", "timeout subido a 120s en pkg/tool/bash.go", "sube el timeout de bash a 120s, subido ya", ""},
		{"commit exempt", "cache hit rate se mantiene en 97% (commit a1b2c3d)", "el cache hit rate se mantiene en 97%", ""},
		{"no adjacent user", "Logo azul se mantiene", "", ""},
		{"one shared token only", "Logo se mantiene", "el logo azul se queda igual", ""},
		{"label with book decisions", "Decisión: logo azul — book/decisions/logo.md", "", ""},
		{"label without book decisions", "Decisión: logo azul", "", "decision_label"},
		{"label after semicolon", "hecho x; acuerdo: y", "", "decision_label"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			is := checkUserStateEcho(c.note, c.adj)
			if c.code == "" {
				if len(is) != 0 {
					t.Fatalf("want accepted, got %v", is)
				}
				return
			}
			if !hasCode(is, c.code) {
				t.Fatalf("want %s, got %v", c.code, codesOf(is))
			}
		})
	}
}

// The one intended deviation from the experiment: a status line with an IP or
// a version is a technical fact even if it shares words with the user's text.
func TestStateEchoIPAndVersionExempt(t *testing.T) {
	adj := "pausar el runner 4412 hasta mañana"
	cases := []struct {
		note     string
		accepted bool
	}{
		{"runner 4412 pausado", false}, // control: same line without IP/version
		{"runner 4412 pausado en 10.0.0.12:8443", true},
		{"runner 4412 pausado en 10.0.0.12", true},
		{"runner 4412 pausado con v0.49.0", true},
		{"runner 4412 pausado con v1.2", true},
		{"runner 4412 pausado con 2.4.1", true},
		{"runner 4412 pausado 1.5", false}, // a decimal is not a version
	}
	for _, c := range cases {
		t.Run(c.note, func(t *testing.T) {
			is := checkUserStateEcho(c.note, adj)
			if c.accepted && len(is) != 0 {
				t.Fatalf("want accepted, got %v", is)
			}
			if !c.accepted && !hasCode(is, "state_echo") {
				t.Fatalf("want state_echo, got %v", codesOf(is))
			}
		})
	}
}

func TestUserRefs(t *testing.T) {
	texts := map[string]string{
		"u001": "hola, respondo a q_a1b2c3d4 con la opción B",
		"u003": "otra cosa",
	}
	cases := []struct {
		name, note string
		code       string
	}{
		{"unit ref", "revisado en u001", "user_ref"},
		{"unit ref upper", "ver U003", "user_ref"},
		{"non-human unit ref", "ver u002 y u009", ""},
		{"quote prefix rejected", "u001«hola»", "user_ref"},
		{"answered q", "respuesta a q_a1b2c3d4", "q_id"},
		{"unanswered q", "pendiente q_ffffffff", ""},
		{"task choice", "tarea #2713 D1-D5=A aplicada", "choice"},
		{"task choice option", "tarea 812: opción B", "choice"},
		{"task id without choice", "#2713 cerrada en el PR", ""},
		{"passive order", "se pidió parar el servicio", "passive"},
		{"passive authorized", "despliegue autorizado", "passive"},
		{"passive approved no ctx", "plan aprobado por todos", "passive"},
		{"approved near CI", "aprobado por el CI", ""},
		{"approved near PR", "el PR aprobado ayer", ""},
		{"approved in tech line", "review aprobado", ""},
		{"approved with CI 33 runes away on another line", "CI\n" + strings.Repeat("x", 30) + " aprobado", ""},
		{"approved with CI 50 runes away on another line", "CI\n" + strings.Repeat("x", 50) + " aprobado", "passive"},
		{"approved with CI 33 runes after on another line", "aprobado x\n" + strings.Repeat("x", 30) + " CI", ""},
		{"approved with CI 50 runes after on another line", "aprobado x\n" + strings.Repeat("x", 50) + " CI", "passive"},
		{"owner attribution es", "el dueño pidió cambiar el timeout", "attrib"},
		{"owner attribution en", "the owner said stop", "attrib"},
		{"the user said", "the user said to stop", "attrib"},
		{"usuario verbo", "usuario dijo que no", "attrib"},
		{"segun el usuario", "según el usuario falla", "attrib"},
		{"bare el usuario", "el usuario ve el botón de login", ""},
		{"bare the user", "the user sees the login button", ""},
		{"clean", "Se corrigió el timeout en bash.go (commit a1b2c3d)", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			is := checkUserRefs(c.note, texts, "forbid_all")
			if c.code == "" {
				if len(is) != 0 {
					t.Fatalf("want accepted, got %v", is)
				}
				return
			}
			if !hasCode(is, c.code) {
				t.Fatalf("want %s, got %v", c.code, codesOf(is))
			}
		})
	}
	if is := checkUserRefs("u001 y el dueño pidió", texts, ""); len(is) != 0 {
		t.Errorf("policy \"\" must accept everything, got %v", is)
	}
}

func TestQuotes(t *testing.T) {
	us := []Unit{{ID: "u001", Human: true}, {ID: "u002"}}
	texts := map[string]string{"u001": "Quiero   revisar la configuración del pipeline hoy"}
	cases := []struct {
		name, note string
		code       string
	}{
		{"ascii long quote of user", `dice "Quiero revisar la configuración del pipeline" y sigue`, "quote"},
		{"ascii short quote ignored", `flag "--no-cache" activado`, ""},
		{"ascii below 5 words", `texto "Quiero revisar la configuración" fin`, ""},
		{"guillemet quote of user", `dice «Quiero revisar la configuración» ya`, "quote"},
		{"curly quote of user", `dice “Quiero revisar la configuración” ya`, "quote"},
		{"guillemet short", `error «not found»`, ""},
		{"guillemet unrelated", `error «connection refused by the proxy»`, ""},
		{"id quote is a user_ref issue elsewhere", `u001«Quiero revisar»`, "quote"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			is := checkQuotes(c.note, us, texts, "forbid_all")
			if c.code == "" {
				if len(is) != 0 {
					t.Fatalf("want accepted, got %v", is)
				}
				return
			}
			if !hasCode(is, c.code) {
				t.Fatalf("want %s, got %v", c.code, codesOf(is))
			}
		})
	}
}

func TestEveryRejectionHasACode(t *testing.T) {
	g := loadGolden(t)
	known := map[string]bool{}
	for _, c := range []string{"cross_user", "user_ref", "q_id", "choice", "passive", "attrib", "quote", "state_echo", "decision_label", "ratio", "min_chars", "max_fold", "min_folds", "drop_user", "elide", "overlap", "protected", "bad_range", "empty_note", "unbalanced"} {
		known[c] = true
	}
	v := V15()
	seen := map[string]bool{}
	for _, c := range g.Cases {
		us := BuildUnits(c.Msgs, c.ConvTokens, c.Keep)
		for _, a := range c.Applies {
			args := a.Args
			if a.Resolve && len(ResolveRanges(us, &args, v)) > 0 {
				continue
			}
			res, _ := Validate(c.Msgs, us, args, v, Texts(c.Msgs, us))
			for _, code := range res.Codes {
				if !known[code] {
					t.Errorf("%s/%s: unknown code %q", c.Name, a.Name, code)
				}
				seen[code] = true
			}
		}
	}
	for code := range known {
		if code != "unbalanced" && !seen[code] {
			t.Errorf("code %q never produced by the golden applies", code)
		}
	}
}

func TestUnbalancedFold(t *testing.T) {
	v := V15()
	msgs, _ := toolPair()
	// Fold only the assistant half of a call/result pair: units built by hand
	// to split it, which BuildUnits never does.
	us := []Unit{
		{ID: "u001", Start: 0, End: 1, Tok: 20000},
		{ID: "u002", Start: 1, End: 2, Tok: 20000, HasOutput: true},
		{ID: "u003", Start: 2, End: 3, Tok: 20000},
		{ID: "u004", Start: 3, End: 4, Tok: 20000, HasOutput: true},
	}
	args := ApplyArgs{Folds: []Fold{{From: "u001", To: "u001", Note: strings.Repeat("x", 800)}, {From: "u003", To: "u004", Note: strings.Repeat("y", 800)}}}
	res, err := Validate(msgs, us, args, v, map[string]string{})
	if err == nil || !hasStr(res.Codes, "unbalanced") {
		t.Fatalf("want unbalanced, got %v %v", res.Codes, err)
	}
	if n := countStr(res.Codes, "unbalanced"); n != 1 {
		t.Errorf("unbalanced %d times, want 1 (second fold is balanced)", n)
	}
}

func hasStr(ss []string, s string) bool { return countStr(ss, s) > 0 }
func countStr(ss []string, s string) int {
	n := 0
	for _, x := range ss {
		if x == s {
			n++
		}
	}
	return n
}

func TestNoteFeedbackAndUserBoundary(t *testing.T) {
	v := V15()
	c := loadGolden(t).Cases[0]
	us := BuildUnits(c.Msgs, c.ConvTokens, c.Keep)
	a := ApplyArgs{Folds: []Fold{{Range: "R2", Note: "  "}, {Range: "R1", Note: "éé"}}}
	if errs := ResolveRanges(us, &a, v); len(errs) > 0 {
		t.Fatal(errs)
	}
	texts := Texts(c.Msgs, us)
	_, err := Validate(c.Msgs, us, a, v, texts)
	if err == nil || !strings.Contains(err.Error(), "R2: add a nonblank note") || !strings.Contains(err.Error(), "R1: 2/386 characters; add 384") {
		t.Fatalf("feedback: %v", err)
	}
	// Even a forged resolved span cannot swallow a user message.
	a.Folds[0].From = us[0].ID
	a.Folds[0].Note = strings.Repeat("x", 1000)
	a.Folds[1].Note = strings.Repeat("y", 1000)
	res, err := Validate(c.Msgs, us, a, v, texts)
	if err == nil || !hasStr(res.Codes, "cross_user") {
		t.Fatalf("expected cross_user: %v", err)
	}
}
