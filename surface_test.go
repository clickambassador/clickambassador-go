package clickambassador

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The whole generated surface against a mock built from the vendored OpenAPI document: every method of
// every service is called once with zero-valued input; the mock checks the request against the
// document and answers with an example made from the response schema; the typed result, marshalled
// back, must equal that example. This catches a wrong path or method, a missing required field or
// header, and any response field the Go types would drop or misread.

type obj = map[string]any

type specMock struct {
	t       *testing.T
	doc     obj
	routes  []specRoute
	hits    map[string]int
	example any // what the last answer carried
}

type specRoute struct {
	method string
	re     *regexp.Regexp
	op     obj
}

func (m *specMock) resolve(s obj) obj {
	if ref, ok := s["$ref"].(string); ok {
		return m.doc["components"].(obj)["schemas"].(obj)[strings.TrimPrefix(ref, "#/components/schemas/")].(obj)
	}
	return s
}

// sample builds a value that satisfies the schema, with every property present and nothing null.
func (m *specMock) sample(s obj) any {
	s = m.resolve(s)
	for _, key := range []string{"anyOf", "oneOf"} {
		if variants, ok := s[key].([]any); ok {
			for _, v := range variants {
				if v.(obj)["type"] != "null" {
					return m.sample(v.(obj))
				}
			}
		}
	}
	if c, ok := s["const"]; ok {
		return c
	}
	if e, ok := s["enum"].([]any); ok {
		return e[0]
	}
	typ, _ := s["type"].(string)
	if list, ok := s["type"].([]any); ok {
		for _, t := range list {
			if t != "null" {
				typ = t.(string)
			}
		}
	}
	switch typ {
	case "string":
		if s["format"] == "date-time" {
			return "2026-01-02T03:04:05Z"
		}
		return "text"
	case "integer":
		return float64(7)
	case "number":
		return 1.5
	case "boolean":
		return true
	case "array":
		return []any{m.sample(s["items"].(obj))}
	case "object":
		out := obj{}
		if props, ok := s["properties"].(obj); ok {
			for k, p := range props {
				out[k] = m.sample(p.(obj))
			}
		} else if ap, ok := s["additionalProperties"].(obj); ok {
			out["key"] = m.sample(ap)
		}
		return out
	}
	return "untyped"
}

func newSpecMock(t *testing.T) (*specMock, *httptest.Server) {
	raw, err := os.ReadFile("openapi/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	m := &specMock{t: t, hits: map[string]int{}}
	if err := json.Unmarshal(raw, &m.doc); err != nil {
		t.Fatal(err)
	}
	for path, item := range m.doc["paths"].(obj) {
		re := regexp.MustCompile("^" + placeholder.ReplaceAllString(path, "[^/]+") + "$")
		for method, op := range item.(obj) {
			m.routes = append(m.routes, specRoute{strings.ToUpper(method), re, op.(obj)})
		}
	}
	// A literal path wins over a templated one that also matches it (/publications/ad-codes, /publications/{id}).
	sort.SliceStable(m.routes, func(i, j int) bool {
		return strings.Count(m.routes[i].re.String(), "[^/]+") < strings.Count(m.routes[j].re.String(), "[^/]+")
	})
	return m, httptest.NewServer(http.HandlerFunc(m.serve))
}

func (m *specMock) serve(w http.ResponseWriter, r *http.Request) {
	for _, route := range m.routes {
		if route.method != r.Method || !route.re.MatchString(r.URL.EscapedPath()) {
			continue
		}
		op := route.op
		id := op["operationId"].(string)
		m.hits[id]++
		fail := func(format string, a ...any) { m.t.Errorf(id+": "+format, a...) }

		if len(op["security"].([]any)) > 0 && r.Header.Get("Authorization") != "Bearer ca_org_test" {
			fail("no Authorization header")
		}
		if (r.Method != http.MethodGet) != (r.Header.Get("Idempotency-Key") != "") {
			fail("Idempotency-Key must be sent on mutating calls only (method %s)", r.Method)
		}
		if got := r.Header.Get("User-Agent"); got != "clickambassador-go/"+Version {
			fail("User-Agent %q", got)
		}
		params, _ := op["parameters"].([]any)
		for _, p := range params {
			p := p.(obj)
			if p["in"] == "query" && p["required"] == true && !r.URL.Query().Has(p["name"].(string)) {
				fail("required query parameter %s is missing", p["name"])
			}
		}
		body, _ := io.ReadAll(r.Body)
		if rb, ok := op["requestBody"].(obj); ok {
			var sent obj
			if err := json.Unmarshal(body, &sent); err != nil {
				fail("body is not a JSON object: %q", body)
			}
			schema := rb["content"].(obj)["application/json"].(obj)["schema"].(obj)
			required, _ := schema["required"].([]any)
			for _, k := range required {
				v, present := sent[k.(string)]
				prop := m.resolve(schema["properties"].(obj)[k.(string)].(obj))
				if !present || (v == nil && prop["type"] == "array") {
					fail("required body field %s is missing or null", k)
				}
			}
		} else if len(body) > 0 {
			fail("unexpected body %q", body)
		}

		for status, res := range op["responses"].(obj) {
			if !strings.HasPrefix(status, "2") {
				continue
			}
			content := res.(obj)["content"].(obj)
			if r.Header.Get("Accept") == "text/csv" {
				m.example = "a,b\n1,2\n"
				w.Header().Set("Content-Type", "text/csv")
				_, _ = io.WriteString(w, "a,b\n1,2\n")
				return
			}
			m.example = m.sample(content["application/json"].(obj)["schema"].(obj))
			w.Header().Set("Content-Type", "application/json")
			var code int
			_, _ = fmt.Sscan(status, &code)
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(m.example)
			return
		}
	}
	m.t.Errorf("no operation for %s %s", r.Method, r.URL.EscapedPath())
	http.NotFound(w, r)
}

// generic is v as plain JSON data.
func generic(t *testing.T, v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEveryOperationAgainstTheDocument(t *testing.T) {
	mock, server := newSpecMock(t)
	defer server.Close()
	client := NewClient(WithAPIKey("ca_org_test"), WithBaseURL(server.URL), WithMaxRetries(0))
	ctx := context.Background()
	methods := 0

	var walk func(name string, v reflect.Value)
	walk = func(name string, v reflect.Value) {
		for i := 0; i < v.NumMethod(); i++ {
			method, fn := v.Type().Method(i), v.Method(i)
			label := name + "." + method.Name
			args := []reflect.Value{reflect.ValueOf(ctx)}
			for j := 1; j < fn.Type().NumIn()-1; j++ { // the last one is opts ...RequestOption
				switch in := fn.Type().In(j); in.Kind() {
				case reflect.String:
					args = append(args, reflect.ValueOf("id 1/2")) // must be escaped into one path segment
				case reflect.Pointer:
					args = append(args, reflect.New(in.Elem()))
				default:
					t.Fatalf("%s: unexpected argument type %s", label, in)
				}
			}
			mock.example = nil
			out := fn.Call(args)
			methods++

			var got, want any
			switch result := out[0].Interface().(type) {
			case interface{ Err() error }: // *Iter[T]
				if !out[0].MethodByName("Next").Call(nil)[0].Bool() {
					t.Errorf("%s: no first item: %v", label, result.Err())
					continue
				}
				got = generic(t, out[0].MethodByName("Value").Call(nil)[0].Interface())
				want = mock.example.(obj)["data"].([]any)[0]
			default:
				if err, _ := out[1].Interface().(error); err != nil {
					t.Errorf("%s: %v", label, err)
					continue
				}
				switch {
				case strings.HasSuffix(method.Name, "CSV"):
					got, want = string(result.([]byte)), mock.example
				case strings.HasSuffix(out[0].Type().String(), "Response"):
					got, want = generic(t, result), mock.example
				default:
					got, want = generic(t, result), mock.example.(obj)["data"]
				}
			}
			if !reflect.DeepEqual(got, want) {
				g, _ := json.Marshal(got)
				w, _ := json.Marshal(want)
				t.Errorf("%s: the typed result does not carry the whole answer\n got  %s\n want %s", label, g, w)
			}
		}
		for i := 0; i < v.Elem().NumField(); i++ {
			if f := v.Elem().Field(i); v.Elem().Type().Field(i).IsExported() && f.Kind() == reflect.Pointer {
				walk(name+"."+v.Elem().Type().Field(i).Name, f)
			}
		}
	}
	root := reflect.ValueOf(client).Elem()
	for i := 0; i < root.NumField(); i++ {
		if root.Type().Field(i).IsExported() {
			walk(root.Type().Field(i).Name, root.Field(i))
		}
	}

	for _, op := range Operations() {
		if mock.hits[op.ID] == 0 {
			t.Errorf("%s has no method", op.ID)
		}
	}
	if len(mock.hits) != len(operations) || len(operations) < 200 {
		t.Errorf("%d operations were called, the table has %d", len(mock.hits), len(operations))
	}
	t.Logf("%d methods over %d operations", methods, len(operations))
}

// The table the transport routes by must agree with the document on what may be retried and dry-run.
func TestOperationTableMatchesTheDocument(t *testing.T) {
	mock, server := newSpecMock(t)
	server.Close()
	for _, route := range mock.routes {
		id := route.op["operationId"].(string)
		op := operations[id]
		if op == nil {
			t.Errorf("%s is not in the table", id)
			continue
		}
		flags := route.op["x-ca-flags"].(obj)
		if op.Method != route.method || op.Mutates != flags["mutates"] || op.MoneyMovement != flags["moneyMovement"] ||
			op.DryRun != route.op["x-ca-dry-run"] || op.Mutates != (op.Method != http.MethodGet) {
			t.Errorf("%s: table entry %+v disagrees with the document", id, *op)
		}
	}
}
