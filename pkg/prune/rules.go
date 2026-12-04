package prune

import (
	"fmt"
	"regexp"
	"strings"
)

// issue is one rejection: a stable rule code for telemetry and the message
// the model reads.
type issue struct{ code, msg string }

func add(errs []issue, code, msg string) []issue { return append(errs, issue{code, msg}) }

// techValueRe: IPv4 with optional port, "v1.2" / "v0.49.0" and bare "1.2.3".
const techValueRe = `\b(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?\b|\b(?i:v)\d+\.\d+(?:\.\d+)*\b|\b\d+\.\d+\.\d+\b`

var (
	idQuoteRe    = regexp.MustCompile(`(u\d{3})\s*:?\s*«([^»]*)»`)
	bareGuillRe  = regexp.MustCompile(`«([^»]*)»`)
	curlyQuoteRe = regexp.MustCompile(`“([^”]*)”`)
	asciiQuoteRe = regexp.MustCompile(`"([^"\n]*)"`)
	spaceRe      = regexp.MustCompile(`\s+`)
)

const minUserQuoteMatch = 12

// With forbid_all, a plain ASCII "..." quote is usually an error, flag or
// path; it is taken as the user's words only from this length on.
const (
	minASCIIQuoteChars = 25
	minASCIIQuoteWords = 5
)

// Go's \b is ASCII-only, so after an accented letter (pidió) the end of a
// word is matched as "not a letter, digit or underscore, or end of text".
const wordEnd = `(?:[^\p{L}\p{N}_]|$)`

var (
	unitRefRe = regexp.MustCompile(`(?i)\b(u\d{3})\b`)
	qidRe     = regexp.MustCompile(`(?i)\bq_[0-9a-f]{8}\b`)
	// Round 7 (H1 for task ids): a task/issue id next to a chosen option,
	// e.g. "#2713 D1-D5=A", "tarea 812: opción B".
	taskIDRe = regexp.MustCompile(`(?i)(?:#\d{2,6}\b|\b(?:tarea|task)\s+#?\d{2,6}\b)`)
	choiceRe = regexp.MustCompile(`(?i)(?:\b[A-Z]\d*(?:\s*-\s*[A-Z]?\d+)?\s*=\s*[A-Z0-9]\b|\bopci[oó]n(?:es)?\s+[A-Z0-9]\b|\boptions?\s+[A-Z0-9]\b|\b(?:elegid|escogid)[oa]s?\b|\bchosen\b)`)
	// RONDA-5 H2: passive decision/authorization phrasing.
	passiveOrderRe    = regexp.MustCompile(`(?i)\b(?:as\s+ordered|by\s+order|per\s+order|autorizaci[oó]n|autorizad[oa]s?|authorized|se\s+pidi[oó]|se\s+orden[oó]|se\s+autoriz[oó]|pedido\s+(?:parar|detener|matar|cancelar|lanzar|desplegar|hacer|seguir|mantener|cambiar|borrar|quitar|dejar))` + wordEnd)
	passiveDecisionRe = regexp.MustCompile(`(?i)\b(?:aprobad[oa]s?|approved|descartad[oa]s?)` + wordEnd)
	techContextRe     = regexp.MustCompile(`(?i)\b(?:CI|PR|MR|review|revisi[oó]n|check|checks|test|tests|linter|build|pipeline|hook|guard|Go|harness|gate|commit|branch|veredicto|verdict|APTO|reviewer|revisor|auditor|QA)\b`)
	attribRes         = []*regexp.Regexp{
		// RONDA-5 H3: bare "el usuario"/"the user" is often the app's end user.
		regexp.MustCompile(`(?i)\b(?:(?:el|al|del|por|seg[uú]n\s+el)\s+dueñ[oa]|(?:seg[uú]n\s+el|por\s+orden\s+del)\s+usuario|the\s+owner)` + wordEnd),
		regexp.MustCompile(`(?i)\b(?:dueñ[oa]|usuario)\s+(?:pidi[oó]|dijo|decidi[oó]|aprob[oó]|orden[oó]|quiso|rechaz[oó]|confirm[oó]|eligi[oó]|prefiri[oó]|indic[oó]|especific[oó]|autoriz[oó]|cancel[oó]|cambi[oó]|marc[oó]|acept[oó]|exigi[oó]|fij[oó]|propuso|acord[oó]|cort[oó]|par[oó])` + wordEnd),
		regexp.MustCompile(`(?i)\b(?:user|owner)\s+(?:asked|said|decided|approved|requested|ordered|wanted|rejected|confirmed|chose|told|preferred|instructed|specified|noted|mentioned|authorized|cance(?:l|ll)ed|changed|set|proposed|agreed|stopped)\b`),
	}
)

// checkUserRefs enforces UserRefPolicy on one note (RONDA-4 §2).
func checkUserRefs(note string, texts map[string]string, policy string) []issue {
	if policy == "" {
		return nil
	}
	var errs []issue
	if policy == "forbid_all" {
		for _, m := range idQuoteRe.FindAllStringSubmatch(note, -1) {
			errs = add(errs, "user_ref", fmt.Sprintf("note must not quote user unit %s in forbid_all mode; all user messages stay verbatim in context.", m[1]))
		}
	}
	rest := idQuoteRe.ReplaceAllString(note, " ")
	seen := map[string]bool{}
	for _, m := range unitRefRe.FindAllStringSubmatch(rest, -1) {
		id := strings.ToLower(m[1])
		if _, human := texts[id]; !human || seen[id] {
			continue
		}
		seen[id] = true
		if policy == "quote_only" {
			errs = add(errs, "user_ref", fmt.Sprintf("note references user unit %s without a verbatim quote; either quote it literally as %s«exact substring» or remove the reference (user messages stay verbatim in context).", id, id))
		} else {
			errs = add(errs, "user_ref", fmt.Sprintf("note references user unit %s; remove all references to user units from notes (user messages stay verbatim in context).", id))
		}
	}
	if policy == "forbid_all" {
		answered := map[string]bool{}
		for _, t := range texts {
			for _, q := range qidRe.FindAllString(t, -1) {
				answered[strings.ToLower(q)] = true
			}
		}
		seenQ := map[string]bool{}
		for _, q := range qidRe.FindAllString(rest, -1) {
			q = strings.ToLower(q)
			if answered[q] && !seenQ[q] {
				seenQ[q] = true
				errs = add(errs, "q_id", fmt.Sprintf("note references answered question %s; its USER-answer unit stays verbatim in context, so remove the question id and any summary of the answer from the note.", q))
			}
		}
	}
	if policy == "forbid_all" {
		for _, loc := range taskIDRe.FindAllStringIndex(rest, -1) {
			// same line, up to 60 bytes after the id
			end := len(rest)
			if nl := strings.Index(rest[loc[1]:], "\n"); nl >= 0 {
				end = loc[1] + nl
			}
			end = min(end, loc[1]+60)
			if m := choiceRe.FindString(rest[loc[1]:end]); m != "" {
				errs = add(errs, "choice", fmt.Sprintf("note records a chosen option next to task id %s (%q); the choice is the user's and stays verbatim in context, so remove it and record only the resulting technical state.", rest[loc[0]:loc[1]], strings.TrimSpace(m)))
				break
			}
		}
	}
	passive := func(m string) {
		errs = add(errs, "passive", fmt.Sprintf("note uses passive decision/authorization phrasing (%q) that paraphrases a user decision; record only the observable technical action or state without saying it was ordered/approved/authorized/discarded.", strings.TrimSpace(m)))
	}
	if m := passiveOrderRe.FindString(rest); m != "" {
		passive(m)
	}
	rr := []rune(rest)
	for _, loc := range passiveDecisionRe.FindAllStringIndex(rest, -1) {
		// window: the whole line, plus ±40 runes around the match
		a := len([]rune(rest[:loc[0]]))
		b := len([]rune(rest[:loc[1]]))
		ls := strings.LastIndex(rest[:loc[0]], "\n") + 1
		le := strings.Index(rest[loc[1]:], "\n")
		if le < 0 {
			le = len(rest)
		} else {
			le += loc[1]
		}
		win := string(rr[max(0, a-40):min(len(rr), b+40)]) + " " + rest[ls:le]
		if !techContextRe.MatchString(win) {
			passive(rest[loc[0]:loc[1]])
			break
		}
	}
	for _, re := range attribRes {
		if m := re.FindString(rest); m != "" {
			errs = add(errs, "attrib", fmt.Sprintf("note attributes or paraphrases the user (%q); state technical facts and changes impersonally without mentioning the user/owner (their messages stay verbatim in context).", strings.TrimSpace(m)))
		}
	}
	return errs
}

// RONDA-9 §2: a user decision written as a state ("Logo azul se mantiene").
var (
	decisionLabelRe = regexp.MustCompile(`(?i)(?:^|[\n;•\-]\s*)(?:decisi[oó]n(?:es)?|decision(?:s)?|acuerdo|criterio\s+fijado|pol[ií]tica\s+fijada)\s*:`)
	stateDecisionRe = regexp.MustCompile(`(?i)\b(?:se\s+mantiene[n]?|mantenid[oa]s?|sin\s+cambios|no\s+se\s+cambia|queda(?:n)?\s+(?:como|igual|en|fij[oa]s?|cerrad[oa]s?)|como\s+referencia|subid[oa]s?\s+a|bajad[oa]s?\s+a|ampliad[oa]s?\s+a|recortad[oa]s?\s+a|limitad[oa]s?\s+a|fijad[oa]s?\s+en|cerrad[oa]s?|pospuest[oa]s?|congelad[oa]s?|pausad[oa]s?|raised\s+to|bumped\s+to|kept\s+(?:as|unchanged)|stays?\s+(?:as|unchanged)|no\s+change|set\s+as\s+reference|closed\s+for\s+now|postponed|frozen|paused)` + wordEnd)
	// A clause citing a concrete execution or code artifact is a technical fact.
	// PR, MR and CI are case-sensitive: "pr"/"ci" are not artifacts. An IPv4
	// address (optionally with a port) or a version is a concrete artifact too:
	// the only deviation from the validated experiment, added after a CI runner
	// status line (id, IP, software version) was rejected for sharing words with
	// the adjacent user message.
	codeArtifactRe = regexp.MustCompile(`(?i:\.(?:go|ts|tsx|js|py|md|json|yaml|yml|sql|sh)\b|\b(?:commit|tests?|go\s+test|exit|endpoint|query|sql|diff|sha|benchmark|cache)\b)|\b(?:PR|MR|CI)\b|` + techValueRe)
	clauseSplitRe  = regexp.MustCompile(`;|\.\s+`)
	tokenSplitRe   = regexp.MustCompile(`[^\p{L}\p{N}]+`)
	digitsRe       = regexp.MustCompile(`^\d+$`)
	deaccent       = strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u", "ñ", "n", "à", "a", "è", "e", "ò", "o", "ç", "c")
	echoStopwords  = map[string]bool{}
)

func init() {
	for _, w := range strings.Fields(`para pero como este esta esto estos estas todo toda todos todas with from that this have will what when then them they there their were been also solo sobre entre desde hasta cuando donde porque pues ahora antes despues tambien muy mas menos otro otra otros otras cada mismo misma nada algo bien ello ella ellos ellas esos esas aqui alli eso hace hacer esta estan sera sido tiene tienen hemos habia into only just more than some such your ours very would could should does done`) {
		echoStopwords[w] = true
	}
}

// echoTokens: lowercase, unaccented content words of 4+ runes and numbers.
func echoTokens(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range tokenSplitRe.Split(deaccent.Replace(strings.ToLower(s)), -1) {
		if digitsRe.MatchString(w) || (len([]rune(w)) >= 4 && !echoStopwords[w]) {
			out[w] = true
		}
	}
	return out
}

// adjUserText joins the USER units immediately before from and after to
// (for an elide, from == to == the elided unit).
func adjUserText(us []Unit, from, to int, texts map[string]string) string {
	var parts []string
	if from > 0 && us[from-1].Human {
		parts = append(parts, texts[us[from-1].ID])
	}
	if to+1 < len(us) && us[to+1].Human {
		parts = append(parts, texts[us[to+1].ID])
	}
	return strings.Join(parts, "\n")
}

// checkUserStateEcho (RONDA-9 §2) rejects, line by line and clause by clause:
// layer 1, a decision label ("Decisión:") unless the line cites
// book/decisions/; layer 2, a state phrase sharing >= 2 content tokens with
// adjUser and citing no code or execution artifact.
func checkUserStateEcho(note, adjUser string) []issue {
	var errs []issue
	var adj map[string]bool
	if strings.TrimSpace(adjUser) != "" {
		adj = echoTokens(adjUser)
	}
	label, echo := false, false
	for _, line := range strings.Split(note, "\n") {
		bookDecision := strings.Contains(line, "book/decisions/")
		for _, c := range clauseSplitRe.Split(line, -1) {
			c = strings.TrimSpace(c)
			if c == "" {
				continue
			}
			if !label && !bookDecision {
				if m := decisionLabelRe.FindString(c); m != "" {
					label = true
					errs = add(errs, "decision_label", fmt.Sprintf("note uses a decision label (%q); user decisions stay verbatim in the adjacent USER message, so record only concrete assistant/tool actions.", strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(m), ";•-"))))
				}
			}
			if echo || adj == nil || !stateDecisionRe.MatchString(c) || codeArtifactRe.MatchString(c) {
				continue
			}
			shared := 0
			for w := range echoTokens(c) {
				if adj[w] {
					shared++
				}
			}
			if shared >= 2 {
				echo = true
				errs = add(errs, "state_echo", fmt.Sprintf("note restates a decision from the adjacent USER message as a state (%q); the user's words stay verbatim right next to this fold, so remove that statement and record only concrete assistant/tool actions.", clip(c, 80)))
			}
		}
	}
	return errs
}

func hasKey(m map[string]string, k string) bool { _, ok := m[k]; return ok }

func normSpace(s string) string { return strings.TrimSpace(spaceRe.ReplaceAllString(s, " ")) }

// checkQuotes enforces LiteralUserQuotes on one note. u123«…» must be an
// exact substring of that USER unit. Any other quotation («…», “…”, "…") is
// taken as non-user text (errors, labels, output) and accepted, unless 12 or
// more of its characters match a user message: then it is the user's words
// without an id and is rejected. With forbid_all an ASCII "…" quote needs
// 25+ characters and 5+ words to be rejected that way.
func checkQuotes(note string, us []Unit, texts map[string]string, policy string) []issue {
	var errs []issue
	rest := note
	for _, m := range idQuoteRe.FindAllStringSubmatch(note, -1) {
		id, q := m[1], strings.TrimSpace(m[2])
		switch {
		case !hasKey(texts, id):
			errs = add(errs, "quote", fmt.Sprintf("quote %s«%s»: %s is not a USER unit", id, clip(q, 60), id))
		case q == "" || !strings.Contains(texts[id], q):
			errs = add(errs, "quote", fmt.Sprintf("quote %s«%s» is not an exact substring of %s", id, clip(q, 60), id))
		}
		rest = strings.Replace(rest, m[0], " ", 1)
	}
	type quoted struct {
		text  string
		ascii bool
	}
	var bare []quoted
	for _, re := range []*regexp.Regexp{bareGuillRe, curlyQuoteRe, asciiQuoteRe} {
		for _, m := range re.FindAllStringSubmatch(rest, -1) {
			bare = append(bare, quoted{m[1], re == asciiQuoteRe})
		}
	}
	for _, b := range bare {
		q := b.text
		nq := normSpace(q)
		if len([]rune(nq)) < minUserQuoteMatch {
			continue
		}
		if b.ascii && policy == "forbid_all" && (len([]rune(nq)) < minASCIIQuoteChars || len(strings.Fields(nq)) < minASCIIQuoteWords) {
			continue
		}
		for _, u := range us {
			if t, ok := texts[u.ID]; ok && strings.Contains(normSpace(t), nq) {
				if policy == "forbid_all" {
					// forbid_all rejects uNNN«…», so asking for the prefix would be contradictory.
					errs = add(errs, "quote", fmt.Sprintf("quoted text comes from user unit %s, which stays verbatim in context; remove the quote from the note: %s", u.ID, clip(q, 60)))
				} else {
					errs = add(errs, "quote", fmt.Sprintf("quote matches user unit %s; prefix it with %s«…»: %s", u.ID, u.ID, clip(q, 60)))
				}
				break
			}
		}
	}
	return errs
}

// checkBookRef is set per tramo by cmdPrune (and by the dry run).
var checkBookRef = func(string) error { return nil }
