package web

import (
	"html/template"
	"regexp"
	"strings"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
)

// bigNames are the services outside Super Intelligence that a sentence about
// them names, when the catalog has them (catalog.CatOther).
var bigNames = []string{"gmail", "slack"}

// big reports whether a service is one of the big services outside the
// subject of the site: nothing says that it is a Super Intelligence service.
func big(v *engine.Service) bool { return v != nil && bigDef(v.Def) }

func bigDef(d *catalog.Service) bool { return d != nil && d.Category == catalog.CatOther }

// about says which services a page is about. A page with one of the big
// services on it does not call its subject Super Intelligence (see plainly).
func (p *Page) about(vs ...*engine.Service) {
	for _, v := range vs {
		p.Plain = p.Plain || big(v)
	}
}

// termRE is the name of the subject before the word it belongs to.
var termRE = regexp.MustCompile(`Super[ \x{00a0}]Intelligence(?: \(AI\))? (\pL)`)

// plainly takes the name of the subject out of a text about a service that is
// not part of it: "Live Super Intelligence (AI) status of Gmail" is "Live
// status of Gmail". A sentence that began with it begins with the next word.
func plainly(s string) string {
	var b strings.Builder

	from := 0

	for _, at := range termRE.FindAllStringSubmatchIndex(s, -1) {
		before, next := s[:at[0]], s[at[2]:at[3]]

		// The start of the text, of a sentence, or of a string in JSON.
		if before == "" || strings.HasSuffix(before, ". ") || strings.HasSuffix(before, `"`) {
			next = strings.ToUpper(next)
		}

		b.WriteString(s[from:at[0]])
		b.WriteString(next)

		from = at[1]
	}

	return b.String() + s[from:]
}

// plain makes the head of a page about a big service say what it is.
func (p *Page) plain() {
	if !p.Plain {
		return
	}

	for _, tail := range tails {
		if searched, ok := strings.CutSuffix(p.Title, tail); ok {
			p.Title = searched + shortTail
		}
	}

	p.Desc = plainly(p.Desc)

	for i := range p.Crumbs {
		p.Crumbs[i].Name = plainly(p.Crumbs[i].Name)
	}

	for i, ld := range p.JSONLD {
		p.JSONLD[i] = template.HTML(plainly(string(ld))) //nolint:gosec // our own JSON-LD, with words of ours taken out
	}
}

// bigOnes names the big services for a sentence: "Gmail and Slack", or ""
// when the snapshot has none of the group.
func bigOnes(s *engine.Snapshot) string {
	var names []string

	for _, slug := range bigNames {
		if v := s.Service(slug); big(v) {
			names = append(names, v.Def.Name)
		}
	}

	for _, v := range s.Services {
		if len(names) == 0 && big(v) {
			names = append(names, v.Def.Name)
		}
	}

	return joinAnd(names)
}

// besides is the sentence about the big services for a text that says what the
// site covers, with a space after it, or "".
func besides(s *engine.Snapshot) string {
	names := bigOnes(s)
	if names == "" {
		return ""
	}

	return "It also has the status of other big services, such as " + names + ". "
}

// moreLine is the line under the home page's list that leads to the big
// services outside the subject. The page above it counts none of them, so the
// line says which of them has a problem now.
type moreLine struct {
	URL, Names string
	Bad        string // "Slack has a problem", "3 have a problem", or ""
}

// moreOf is the line, or nil on a site that watches none of them.
func moreOf(s *engine.Snapshot) *moreLine {
	names := bigOnes(s)
	if names == "" {
		return nil
	}

	l := &moreLine{URL: "/tools/" + string(catalog.CatOther), Names: names}

	var bad []string

	for _, v := range s.Services {
		if big(v) && rated(v) && v.Status.Bad() {
			bad = append(bad, v.Def.Name)
		}
	}

	switch n := len(bad); {
	case s.MonitoringDegraded, n == 0:
	case n <= 2:
		l.Bad = joinAnd(bad) + plural(n, " has", " have") + " a problem now"
	default:
		l.Bad = Count(n, "has", "have") + " a problem now"
	}

	return l
}
