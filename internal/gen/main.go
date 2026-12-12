// Command gen writes the typed surface of the SDK (types.gen.go, services.gen.go, operations.gen.go)
// from the vendored OpenAPI document. Run it with `go generate ./...` from the repository root.
//
//	go run ./internal/gen            regenerate from openapi/openapi.json
//	go run ./internal/gen -fetch     download the live document first, then regenerate
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

const liveURL = "https://clickambassador.com/api/v1/openapi.json"

// ---- OpenAPI document ----

type typeList []string

func (t *typeList) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*t = []string{one}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(t))
}

// props keeps the document's property order, which reads better than alphabetical (id first).
type props struct {
	Keys []string
	M    map[string]*schema
}

func (p *props) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	if _, err := dec.Token(); err != nil {
		return err
	}
	p.M = map[string]*schema{}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return err
		}
		s := &schema{}
		if err := dec.Decode(s); err != nil {
			return err
		}
		p.Keys = append(p.Keys, k.(string))
		p.M[k.(string)] = s
	}
	return nil
}

type schema struct {
	Ref         string          `json:"$ref"`
	Type        typeList        `json:"type"`
	Props       *props          `json:"properties"`
	Required    []string        `json:"required"`
	Items       *schema         `json:"items"`
	AnyOf       []*schema       `json:"anyOf"`
	OneOf       []*schema       `json:"oneOf"`
	Enum        []any           `json:"enum"`
	Const       any             `json:"const"`
	Format      string          `json:"format"`
	Description string          `json:"description"`
	AddProps    json.RawMessage `json:"additionalProperties"`

	union []*schema // set by flat: two or more non-null variants
}

type param struct {
	Ref         string  `json:"$ref"`
	Name        string  `json:"name"`
	In          string  `json:"in"`
	Required    bool    `json:"required"`
	Description string  `json:"description"`
	Schema      *schema `json:"schema"`
}

type media struct {
	Schema *schema `json:"schema"`
}

type operation struct {
	ID          string   `json:"operationId"`
	Summary     string   `json:"summary"`
	Description string   `json:"description"`
	Audience    string   `json:"x-ca-audience"`
	Scopes      []string `json:"x-ca-scopes"`
	Flags       struct {
		Mutates       bool `json:"mutates"`
		Idempotent    bool `json:"idempotent"`
		Destructive   bool `json:"destructive"`
		MoneyMovement bool `json:"moneyMovement"`
	} `json:"x-ca-flags"`
	DryRun      bool    `json:"x-ca-dry-run"`
	Parameters  []param `json:"parameters"`
	RequestBody *struct {
		Content map[string]media `json:"content"`
	} `json:"requestBody"`
	Responses map[string]struct {
		Content map[string]media `json:"content"`
	} `json:"responses"`
	Security []map[string][]string `json:"security"`

	method, path string
}

type document struct {
	Info struct {
		Version string `json:"version"`
	} `json:"info"`
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas map[string]*schema `json:"schemas"`
	} `json:"components"`
}

// ---- Names ----

var initialisms = map[string]string{
	"id": "ID", "ids": "IDs", "url": "URL", "urls": "URLs", "uri": "URI", "api": "API", "cpm": "CPM",
	"bps": "BPS", "csv": "CSV", "utm": "UTM", "html": "HTML", "json": "JSON", "ip": "IP",
}

// words splits camelCase, snake_case and dotted names into words.
func words(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = nil
		}
	}
	var prev rune
	for _, r := range s {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
		prev = r
	}
	flush()
	return out
}

func pascal(s string) string {
	var b strings.Builder
	for _, w := range words(s) {
		if up, ok := initialisms[strings.ToLower(w)]; ok {
			b.WriteString(up)
		} else {
			b.WriteString(strings.ToUpper(w[:1]) + w[1:])
		}
	}
	name := b.String()
	if name == "" || unicode.IsDigit(rune(name[0])) {
		name = "X" + name
	}
	return name
}

var keywords = map[string]bool{"type": true, "func": true, "range": true, "map": true, "var": true, "package": true, "import": true, "default": true, "interface": true, "select": true, "go": true, "params": true, "opts": true, "ctx": true}

// argName is the Go name of a path parameter: creatorId -> creatorID.
func argName(s string) string {
	p := pascal(s)
	ws := words(s)
	first := strings.ToLower(ws[0])
	name := first + strings.TrimPrefix(p, pascal(ws[0]))
	if keywords[name] {
		name += "_"
	}
	return name
}

// ---- Generator ----

type kind int

const (
	scalar kind = iota
	strct
	slice
	mapk
	anyk
)

type gen struct {
	doc   document
	decls map[string]string  // type name -> declaration
	field map[string]string  // "Struct.Field" -> Go type
	from  map[string]*schema // type name -> the schema it was declared from
	comp  map[string]*schema // Go name of a component schema -> the schema
}

func (g *gen) fail(format string, a ...any) {
	log.Fatalf("gen: "+format, a...)
}

// flat strips nullability and unwraps a union that has one real variant.
func (g *gen) flat(s *schema) (*schema, bool) {
	if s == nil {
		return &schema{}, false
	}
	nullable := false
	if variants := append(append([]*schema{}, s.AnyOf...), s.OneOf...); len(variants) > 0 {
		var keep []*schema
		for _, v := range variants {
			if len(v.Type) == 1 && v.Type[0] == "null" {
				nullable = true
			} else {
				keep = append(keep, v)
			}
		}
		if len(keep) == 1 {
			out, n := g.flat(keep[0])
			if out.Description == "" && s.Description != "" {
				c := *out
				c.Description = s.Description
				out = &c
			}
			return out, nullable || n
		}
		return &schema{union: keep, Description: s.Description}, nullable
	}
	if len(s.Type) > 1 {
		c := *s
		c.Type = nil
		for _, t := range s.Type {
			if t == "null" {
				nullable = true
			} else {
				c.Type = append(c.Type, t)
			}
		}
		return &c, nullable
	}
	return s, nullable
}

func (g *gen) component(ref string) (string, *schema) {
	name := strings.TrimPrefix(ref, "#/components/schemas/")
	s, ok := g.doc.Components.Schemas[name]
	if !ok {
		g.fail("unknown $ref %s", ref)
	}
	return name, s
}

// merge folds the object variants of a union into one object whose fields are the union of theirs.
// A field is required only when every variant requires it; a field whose shape differs between
// variants becomes untyped. Returns nil when a variant is not an object.
func (g *gen) merge(variants []*schema) *schema {
	out := &schema{Type: typeList{"object"}, Props: &props{M: map[string]*schema{}}}
	required := map[string]int{}
	for _, v := range variants {
		v, _ = g.flat(v)
		if v.Ref != "" {
			_, c := g.component(v.Ref)
			v, _ = g.flat(c)
		}
		if v.union != nil {
			v = g.merge(v.union)
		}
		if v == nil || v.Props == nil || len(v.Props.Keys) == 0 {
			return nil
		}
		for _, k := range v.Props.Keys {
			p := v.Props.M[k]
			if c, ok := p.Const.(string); ok {
				p = &schema{Type: typeList{"string"}, Enum: []any{c}, Description: p.Description}
			}
			have, ok := out.Props.M[k]
			switch {
			case !ok:
				out.Props.Keys = append(out.Props.Keys, k)
				out.Props.M[k] = p
			case strings.Join(p.Type, "") == "string" && p.Enum != nil && strings.Join(have.Type, "") == "string" && have.Enum != nil:
				c := *have
				c.Enum = append(append([]any{}, have.Enum...), p.Enum...)
				out.Props.M[k] = &c
			case !sameShape(have, p):
				out.Props.M[k] = &schema{Description: have.Description}
			}
		}
		for _, k := range v.Required {
			required[k]++
		}
	}
	for _, k := range out.Props.Keys {
		if required[k] == len(variants) {
			out.Required = append(out.Required, k)
		}
	}
	return out
}

func sameShape(a, b *schema) bool {
	x, y := *a, *b
	x.Description, y.Description = "", ""
	return reflect.DeepEqual(x, y)
}

func (g *gen) kindOf(s *schema) kind {
	s, _ = g.flat(s)
	switch {
	case s.Ref != "":
		_, c := g.component(s.Ref)
		return g.kindOf(c)
	case s.union != nil:
		if g.merge(s.union) != nil {
			return strct
		}
		return anyk
	case len(s.Type) == 0:
		return anyk
	}
	switch s.Type[0] {
	case "array":
		return slice
	case "object":
		if s.Props != nil && len(s.Props.Keys) > 0 {
			return strct
		}
		return mapk
	}
	return scalar
}

// inline names an inline object type. The hint is taken as is unless a component schema or an earlier
// inline type already has that name: the same shape is then the same type (the document sometimes
// inlines a copy of a named schema), and a different shape gets a "Value" suffix.
func (g *gen) inline(hint string, s *schema, req bool) string {
	for {
		old, ok := g.from[hint]
		if c, isComp := g.comp[hint]; isComp {
			old, ok = c, true
		}
		if !ok {
			g.declStruct(hint, s, req, nil)
			return hint
		}
		if sameShape(old, s) {
			return hint
		}
		hint += "Value"
	}
}

// goType returns the Go type for a schema, declaring structs (named from hint) as it meets them.
func (g *gen) goType(s *schema, hint string, req bool) (string, kind) {
	s, _ = g.flat(s)
	k := g.kindOf(s)
	switch {
	case s.Ref != "":
		name, _ := g.component(s.Ref)
		return pascal(name), k
	case s.union != nil:
		if m := g.merge(s.union); m != nil {
			m.Description = s.Description
			return g.inline(hint, m, req), strct
		}
		return "any", anyk
	case len(s.Type) == 0:
		return "any", anyk
	}
	switch s.Type[0] {
	case "string":
		if s.Format == "date-time" {
			return "Time", scalar
		}
		return "string", scalar
	case "integer":
		return "int64", scalar
	case "number":
		return "float64", scalar
	case "boolean":
		return "bool", scalar
	case "array":
		t, _ := g.goType(s.Items, hint+"Item", req)
		return "[]" + t, slice
	case "object":
		if k == strct {
			return g.inline(hint, s, req), strct
		}
		var ap schema
		if len(s.AddProps) > 0 && s.AddProps[0] == '{' {
			if err := json.Unmarshal(s.AddProps, &ap); err != nil {
				g.fail("%s: %v", hint, err)
			}
		}
		t, _ := g.goType(&ap, hint+"Value", req)
		return "map[string]" + t, mapk
	}
	g.fail("%s: unsupported type %v", hint, s.Type)
	return "", anyk
}

var blank = regexp.MustCompile(`\s+`)

// comment renders text as // lines, wrapped.
func comment(indent, text string) string {
	var b strings.Builder
	for _, para := range strings.Split(strings.TrimSpace(text), "\n") {
		line := indent + "//"
		for _, w := range strings.Fields(para) {
			if len(line)+1+len(w) > 110 && len(line) > len(indent)+2 {
				b.WriteString(line + "\n")
				line = indent + "//"
			}
			line += " " + w
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func enumNote(s *schema) string {
	e := s.Enum
	if e == nil && s.Items != nil {
		e = s.Items.Enum
	}
	if len(e) == 0 {
		return ""
	}
	parts := make([]string, len(e))
	for i, v := range e {
		parts[i] = fmt.Sprint(v)
	}
	return "One of: " + strings.Join(parts, ", ") + "."
}

func fieldDoc(s *schema) string {
	text := blank.ReplaceAllString(s.Description, " ")
	if text != "" && !strings.HasSuffix(text, ".") {
		text += "."
	}
	if n := enumNote(s); n != "" {
		text = strings.TrimSpace(text + " " + n)
	}
	if text == "" {
		return ""
	}
	return comment("\t", text)
}

// declStruct declares a struct for an object schema. Request-side structs (req) get a MarshalJSON that
// sends required empty lists as [] and leaves out what was not set. query adds URL-only fields, which
// are never part of the JSON body.
func (g *gen) declStruct(name string, s *schema, req bool, query []param) {
	if _, dup := g.from[name]; dup {
		g.fail("type %s declared twice", name)
	}
	g.from[name] = s
	var b, marshal strings.Builder
	if s.Description != "" {
		b.WriteString(comment("", name+": "+blank.ReplaceAllString(s.Description, " ")))
	}
	fmt.Fprintf(&b, "type %s struct {\n", name)
	seen := map[string]bool{}
	field := func(goName string) {
		if seen[goName] {
			g.fail("%s: field %s twice", name, goName)
		}
		seen[goName] = true
	}
	for _, p := range query {
		ps, _ := g.flat(p.Schema)
		t := map[string]string{"string": "string", "integer": "int64", "boolean": "*bool"}[strings.Join(ps.Type, "")]
		if t == "" {
			g.fail("%s: query parameter %s has unsupported type %v", name, p.Name, ps.Type)
		}
		if p.Required && t == "*bool" {
			t = "bool"
		}
		doc := *ps
		if doc.Description == "" {
			doc.Description = p.Description
		}
		if p.Required {
			doc.Description = strings.TrimSpace("Required. " + doc.Description)
		}
		field(pascal(p.Name))
		fmt.Fprintf(&b, "%s\t%s %s `json:\"-\"`\n", fieldDoc(&doc), pascal(p.Name), t)
	}
	if s.Props != nil {
		for _, key := range s.Props.Keys {
			ps := s.Props.M[key]
			fs, nullable := g.flat(ps)
			required := false
			for _, r := range s.Required {
				required = required || r == key
			}
			goName := pascal(key)
			field(goName)
			t, k := g.goType(ps, name+goName, req)
			pointer := k == scalar || k == strct
			tag := key
			doc := *fs
			switch {
			case req && nullable:
				t = "Nullable[" + t + "]"
				if required {
					fmt.Fprintf(&marshal, "\tm[%q] = p.%s\n", key, goName)
				} else {
					fmt.Fprintf(&marshal, "\tif p.%s.set {\n\t\tm[%q] = p.%s\n\t}\n", goName, key, goName)
				}
			case req && required:
				doc.Description = strings.TrimSpace("Required. " + doc.Description)
				switch k {
				case slice:
					fmt.Fprintf(&marshal, "\tm[%q] = orEmpty(p.%s)\n", key, goName)
				case mapk:
					fmt.Fprintf(&marshal, "\tm[%q] = orEmptyMap(p.%s)\n", key, goName)
				default:
					fmt.Fprintf(&marshal, "\tm[%q] = p.%s\n", key, goName)
				}
			case req:
				if pointer {
					t = "*" + t
				}
				fmt.Fprintf(&marshal, "\tif p.%s != nil {\n\t\tm[%q] = p.%s\n\t}\n", goName, key, goName)
			case nullable || !required:
				if pointer {
					t = "*" + t
				}
				tag += ",omitempty"
			}
			g.field[name+"."+goName] = t
			fmt.Fprintf(&b, "%s\t%s %s `json:%q`\n", fieldDoc(&doc), goName, t, tag)
		}
	}
	b.WriteString("}\n")
	if req && s.Props != nil {
		fmt.Fprintf(&b, "\n// MarshalJSON sends required fields always and optional fields only when set.\nfunc (p %s) MarshalJSON() ([]byte, error) {\n\tm := map[string]any{}\n%s\treturn json.Marshal(m)\n}\n", name, marshal.String())
	}
	g.decls[name] = b.String()
}

type node struct {
	segs     []string
	children map[string]*node
	ops      []*operation
}

func (n *node) typeName() string { return pascal(strings.Join(n.segs, ".")) + "Service" }

func (n *node) childNames() []string {
	names := make([]string, 0, len(n.children))
	for k := range n.children {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

var placeholder = regexp.MustCompile(`\{([^}]+)\}`)

func flagsNote(op *operation) string {
	var f []string
	if !op.Flags.Mutates {
		f = append(f, "read only")
	}
	if op.Flags.Idempotent && op.Flags.Mutates {
		f = append(f, "idempotent")
	}
	if op.Flags.Destructive {
		f = append(f, "destructive")
	}
	if op.Flags.MoneyMovement {
		f = append(f, "moves money")
	}
	note := fmt.Sprintf("%s %s. Audience: %s.", op.method, op.path, op.Audience)
	switch {
	case len(op.Security) == 0:
		note += " No credentials needed."
	case len(op.Scopes) > 0:
		note += " Scopes: " + strings.Join(op.Scopes, ", ") + "."
	default:
		note += " Any valid token."
	}
	note += " Flags: " + strings.Join(f, ", ") + "."
	if op.DryRun {
		note += " Supports WithDryRun."
	}
	return note
}

// method writes the Go methods of one operation and declares its parameter and response types.
func (g *gen) method(b *strings.Builder, svc string, op *operation) string {
	segs := strings.Split(op.ID, ".")
	name := pascal(segs[len(segs)-1])
	opName := pascal(op.ID)

	var pathArgs, query []param
	byName := map[string]param{}
	for _, p := range op.Parameters {
		byName[p.Name] = p
		if p.In == "query" {
			query = append(query, p)
		}
	}
	for _, m := range placeholder.FindAllStringSubmatch(op.path, -1) {
		p, ok := byName[m[1]]
		if !ok || p.In != "path" {
			g.fail("%s: path parameter %s is not declared", op.ID, m[1])
		}
		pathArgs = append(pathArgs, p)
	}

	var body *schema
	if op.RequestBody != nil {
		m, ok := op.RequestBody.Content["application/json"]
		if !ok {
			g.fail("%s: request body is not JSON", op.ID)
		}
		body, _ = g.flat(m.Schema)
		if body.union != nil {
			body = g.merge(body.union)
		}
		if body == nil || body.Props == nil {
			g.fail("%s: request body is not an object", op.ID)
		}
	}

	sig := "ctx context.Context"
	args := "nil"
	if len(pathArgs) > 0 {
		var names []string
		for _, p := range pathArgs {
			sig += ", " + argName(p.Name) + " string"
			names = append(names, argName(p.Name))
		}
		args = "[]string{" + strings.Join(names, ", ") + "}"
	}
	pre, queryArg, bodyArg := "", "nil", "nil"
	if body != nil || len(query) > 0 {
		paramsType := opName + "Params"
		s := body
		if s == nil {
			s = &schema{}
		}
		c := *s
		c.Description = "the input of " + op.ID + "."
		g.declStruct(paramsType, &c, body != nil, query)
		sig += ", params *" + paramsType
		pre = "\tif params == nil {\n\t\tparams = &" + paramsType + "{}\n\t}\n"
		if body != nil {
			bodyArg = "params"
		}
		if len(query) > 0 {
			queryArg = "params.query()"
			var q strings.Builder
			fmt.Fprintf(&q, "func (p *%s) query() url.Values {\n\tq := url.Values{}\n", paramsType)
			for _, p := range query {
				ps, _ := g.flat(p.Schema)
				f := "p." + pascal(p.Name)
				switch {
				case ps.Type[0] == "string" && p.Required:
					fmt.Fprintf(&q, "\tq.Set(%q, %s)\n", p.Name, f)
				case ps.Type[0] == "string":
					fmt.Fprintf(&q, "\tif %s != \"\" {\n\t\tq.Set(%q, %s)\n\t}\n", f, p.Name, f)
				case ps.Type[0] == "integer":
					fmt.Fprintf(&q, "\tif %s != 0 {\n\t\tq.Set(%q, strconv.FormatInt(%s, 10))\n\t}\n", f, p.Name, f)
				case p.Required:
					fmt.Fprintf(&q, "\tq.Set(%q, strconv.FormatBool(%s))\n", p.Name, f)
				default:
					fmt.Fprintf(&q, "\tif %s != nil {\n\t\tq.Set(%q, strconv.FormatBool(*%s))\n\t}\n", f, p.Name, f)
				}
			}
			q.WriteString("\treturn q\n}\n")
			g.decls[paramsType] += "\n" + q.String()
		}
	}
	sig += ", opts ...RequestOption"

	var ok media
	csv := false
	for status, r := range op.Responses {
		if strings.HasPrefix(status, "2") {
			ok = r.Content["application/json"]
			_, csv = r.Content["text/csv"]
		}
	}
	rs, _ := g.flat(ok.Schema)
	if rs.Props == nil || rs.Props.M["data"] == nil {
		g.fail("%s: the response has no data field", op.ID)
	}

	doc := comment("", fmt.Sprintf("%s runs %s. %s", name, op.ID, strings.TrimSuffix(op.Summary, ".")+".")) +
		"//\n" + comment("", op.Description) + "//\n" + comment("", flagsNote(op))
	call := fmt.Sprintf("s.t.do(ctx, %q, %s, %s, %s", op.ID, args, queryArg, bodyArg)

	b.WriteString(doc)
	if len(rs.Props.Keys) == 1 {
		t, k := g.goType(rs.Props.M["data"], opName+"Result", false)
		if k == strct {
			t = "*" + t
		}
		fmt.Fprintf(b, "func (s *%s) %s(%s) (%s, error) {\n%s\tvar out struct {\n\t\tData %s `json:\"data\"`\n\t}\n\terr := %s, &out, opts)\n\treturn out.Data, err\n}\n\n", svc, name, sig, t, pre, t, call)
	} else {
		g.declStruct(opName+"Response", rs, false, nil)
		fmt.Fprintf(b, "func (s *%s) %s(%s) (*%sResponse, error) {\n%s\tvar out %sResponse\n\tif err := %s, &out, opts); err != nil {\n\t\treturn nil, err\n\t}\n\treturn &out, nil\n}\n\n", svc, name, sig, opName, pre, opName, call)
	}
	methods := name

	// Every page: lists that answer with a pagination object and take offset or page.
	advance := ""
	for _, p := range query {
		if p.Name == "offset" || p.Name == "page" {
			advance = p.Name
		}
	}
	if rs.Props.M["pagination"] != nil && advance != "" {
		item := g.field[opName+"Response.Data"]
		if !strings.HasPrefix(item, "[]") {
			g.fail("%s: paginated data is not a list", op.ID)
		}
		item = strings.TrimPrefix(item, "[]")
		fmt.Fprintf(b, "// %sAll iterates over every item of %s, fetching pages as needed, starting from the\n// %s in params.\nfunc (s *%s) %sAll(%s) *Iter[%s] {\n%s\treturn newIter[%s](ctx, s.t, %q, %s, %s, %q, opts)\n}\n\n",
			name, op.ID, advance, svc, name, sig, item, pre, item, op.ID, args, queryArg, advance)
		methods += " " + name + "All"
	}
	if csv {
		fmt.Fprintf(b, "// %sCSV runs %s with Accept: text/csv and returns the report as CSV bytes.\nfunc (s *%s) %sCSV(%s) ([]byte, error) {\n%s\tvar out []byte\n\terr := %s, &out, append(opts, withAccept(\"text/csv\")))\n\treturn out, err\n}\n\n", name, op.ID, svc, name, sig, pre, call)
		methods += " " + name + "CSV"
	}
	return methods
}

func (g *gen) services(root *node) string {
	var b strings.Builder
	b.WriteString("// Client calls the Click Ambassador API. Create one with NewClient. Operations are grouped the way\n// their ids are: campaigns.program.check is client.Campaigns.Program.Check.\ntype Client struct {\n\tt *transport\n\n")
	for _, name := range root.childNames() {
		fmt.Fprintf(&b, "\t%s *%s\n", pascal(name), root.children[name].typeName())
	}
	b.WriteString("}\n\nfunc newClient(t *transport) *Client {\n\treturn &Client{\n\t\tt: t,\n")
	for _, name := range root.childNames() {
		fmt.Fprintf(&b, "\t\t%s: new%s(t),\n", pascal(name), root.children[name].typeName())
	}
	b.WriteString("\t}\n}\n\n")

	var walk func(n *node)
	walk = func(n *node) {
		tn := n.typeName()
		fmt.Fprintf(&b, "// %s groups the %s.* operations.\ntype %s struct {\n\tt *transport\n\n", tn, strings.Join(n.segs, "."), tn)
		taken := map[string]bool{}
		for _, name := range n.childNames() {
			taken[pascal(name)] = true
			fmt.Fprintf(&b, "\t%s *%s\n", pascal(name), n.children[name].typeName())
		}
		fmt.Fprintf(&b, "}\n\nfunc new%s(t *transport) *%s {\n\treturn &%s{\n\t\tt: t,\n", tn, tn, tn)
		for _, name := range n.childNames() {
			fmt.Fprintf(&b, "\t\t%s: new%s(t),\n", pascal(name), n.children[name].typeName())
		}
		b.WriteString("\t}\n}\n\n")
		sort.Slice(n.ops, func(i, j int) bool { return n.ops[i].ID < n.ops[j].ID })
		for _, op := range n.ops {
			for _, m := range strings.Fields(g.method(&b, tn, op)) {
				if taken[m] {
					g.fail("%s: %s is both a method and a group or another method of %s", op.ID, m, tn)
				}
				taken[m] = true
			}
		}
		for _, name := range n.childNames() {
			walk(n.children[name])
		}
	}
	for _, name := range root.childNames() {
		walk(root.children[name])
	}
	return b.String()
}

const header = "// Code generated by internal/gen from openapi/openapi.json; DO NOT EDIT.\n\npackage clickambassador\n\n"

func write(dir, name, src string) {
	out, err := format.Source([]byte(header + src))
	if err != nil {
		_ = os.WriteFile(filepath.Join(dir, name+".broken"), []byte(header+src), 0o644)
		log.Fatalf("gen: %s does not parse: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), out, 0o644); err != nil {
		log.Fatal(err)
	}
}

func fetch(path string) {
	client := &http.Client{Timeout: 60 * time.Second}
	res, err := client.Get(liveURL)
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 {
		log.Fatalf("gen: fetching %s: status %d, %v", liveURL, res.StatusCode, err)
	}
	var pretty bytes.Buffer // indented, in the document's own key order, so diffs are readable
	if err := json.Indent(&pretty, raw, "", "  "); err != nil {
		log.Fatal(err)
	}
	pretty.WriteByte('\n')
	if err := os.WriteFile(path, pretty.Bytes(), 0o644); err != nil {
		log.Fatal(err)
	}
}

func main() {
	spec := flag.String("spec", "openapi/openapi.json", "the vendored OpenAPI document")
	out := flag.String("out", ".", "the package directory")
	doFetch := flag.Bool("fetch", false, "download the live document into -spec first")
	flag.Parse()
	if *doFetch {
		fetch(*spec)
	}
	raw, err := os.ReadFile(*spec)
	if err != nil {
		log.Fatal(err)
	}
	g := &gen{decls: map[string]string{}, field: map[string]string{}, from: map[string]*schema{}}
	if err := json.Unmarshal(raw, &g.doc); err != nil {
		log.Fatal(err)
	}

	// Component schemas become named types.
	components := make([]string, 0, len(g.doc.Components.Schemas))
	for name := range g.doc.Components.Schemas {
		components = append(components, name)
	}
	sort.Strings(components)
	g.comp = map[string]*schema{}
	for _, name := range components {
		if g.comp[pascal(name)] != nil {
			g.fail("two component schemas are named %s in Go", pascal(name))
		}
		g.comp[pascal(name)] = g.doc.Components.Schemas[name]
	}
	for _, name := range components {
		s := g.doc.Components.Schemas[name]
		goName := pascal(name)
		if name == "Error" {
			continue // the error envelope is the hand-written Error type (errors.go)
		}
		fs, _ := g.flat(s)
		if fs.union != nil {
			if m := g.merge(fs.union); m != nil {
				m.Description = fs.Description
				fs = m
			}
		}
		if g.kindOf(s) == strct {
			g.declStruct(goName, fs, false, nil)
		} else {
			t, _ := g.goType(s, goName+"Value", false)
			g.decls[goName] = fmt.Sprintf("type %s = %s\n", goName, t)
		}
	}

	root := &node{children: map[string]*node{}}
	var ops []*operation
	for path, item := range g.doc.Paths {
		for method, raw := range item {
			op := &operation{method: strings.ToUpper(method), path: path}
			if err := json.Unmarshal(raw, op); err != nil {
				g.fail("%s %s: %v", method, path, err)
			}
			ops = append(ops, op)
			segs := strings.Split(op.ID, ".")
			if len(segs) < 2 {
				g.fail("operation id %q has no resource", op.ID)
			}
			n := root
			for i, seg := range segs[:len(segs)-1] {
				if n.children[seg] == nil {
					n.children[seg] = &node{segs: segs[:i+1], children: map[string]*node{}}
				}
				n = n.children[seg]
			}
			n.ops = append(n.ops, op)
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].ID < ops[j].ID })

	services := "import \"context\"\n\n" + g.services(root)

	names := make([]string, 0, len(g.decls))
	for name := range g.decls {
		names = append(names, name)
	}
	sort.Strings(names)
	var types strings.Builder
	types.WriteString("import (\n\t\"encoding/json\"\n\t\"net/url\"\n\t\"strconv\"\n)\n\n")
	for _, name := range names {
		types.WriteString(g.decls[name] + "\n")
	}

	var table strings.Builder
	fmt.Fprintf(&table, "// APIVersion is the version of the API document this package was generated from.\nconst APIVersion = %q\n\n", g.doc.Info.Version)
	table.WriteString("var operations = map[string]*Operation{\n")
	for _, op := range ops {
		fmt.Fprintf(&table, "\t%q: {ID: %q, Method: %q, Path: %q, Summary: %q, Audience: %q, Scopes: %#v, Public: %t, Mutates: %t, Idempotent: %t, Destructive: %t, MoneyMovement: %t, DryRun: %t},\n",
			op.ID, op.ID, op.method, op.path, op.Summary, op.Audience, op.Scopes, len(op.Security) == 0, op.Flags.Mutates, op.Flags.Idempotent, op.Flags.Destructive, op.Flags.MoneyMovement, op.DryRun)
	}
	table.WriteString("}\n")

	write(*out, "services.gen.go", services)
	write(*out, "types.gen.go", types.String())
	write(*out, "operations.gen.go", table.String())
	fmt.Printf("gen: %d operations, %d types (API document %s)\n", len(ops), len(names), g.doc.Info.Version)
}
