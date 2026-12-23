package query

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

type item struct {
	name   string
	state  string
	code   int64
	at     time.Time
	ok     bool
	tags   []string
	labels map[string]string
	gap    bool // every field but name is Unknown
}

func testFields() Set[item] {
	field := func(name string, kind Kind, get func(item) Value, values ...string) Field[item] {
		return Field[item]{
			Name: name, Kind: kind, Values: values, Description: "the " + name,
			Get: func(i item) Value {
				if i.gap && name != "name" {
					return Unknown()
				}

				return get(i)
			},
		}
	}

	return NewSet(
		func(i item, word string) bool { return strings.Contains(strings.ToLower(i.name), word) },
		field("name", Text, func(i item) Value { return TextValue(i.name) }),
		field("state", Keyword, func(i item) Value { return TextValue(i.state) },
			"running", "failed", "Paused"),
		field("code", Number, func(i item) Value { return NumberValue(i.code) }),
		field("at", Time, func(i item) Value { return TimeValue(i.at) }),
		field("ok", Bool, func(i item) Value { return BoolValue(i.ok) }),
		field("tag", List, func(i item) Value { return ListValue(i.tags) }),
		field("label", Map, func(i item) Value { return MapValue(i.labels) }),
		field("service", Ref, func(i item) Value { return RefValue(i.name, "id-"+i.state) }),
	)
}

func matches(t *testing.T, input string, i item) bool {
	t.Helper()

	predicate, err := Compile(input, testFields())
	if err != nil {
		t.Fatalf("Compile(%q): %v", input, err)
	}

	return predicate.Match(i)
}

func check(t *testing.T, input string, yes, no item) {
	t.Helper()

	if !matches(t, input, yes) {
		t.Errorf("%q does not match %+v", input, yes)
	}

	if matches(t, input, no) {
		t.Errorf("%q matches %+v", input, no)
	}
}

func TestOperators(t *testing.T) {
	web, api := item{name: "Web-Frontend"}, item{name: "api"}
	failed, running := item{state: "failed"}, item{state: "running"}
	three, five := item{code: 3}, item{code: 5}
	noon := item{at: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
	midnight := item{at: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	shop := item{labels: map[string]string{"com.docker.stack.namespace": "Shop"}}
	flag := item{labels: map[string]string{"Beta": ""}}
	deploy := item{tags: []string{"Deploy", "prod"}}
	none := item{}

	for _, tt := range []struct {
		query   string
		yes, no item
	}{
		{"name:web", web, api},
		{"name:*", web, none},
		{"name = web-frontend", web, api},
		{"name = web", item{name: "WEB"}, web},
		{`name = "web*"`, web, api},
		{`name = "*END"`, web, api},
		{`name = "*b-f*"`, web, api},
		{`name = "front*"`, item{name: "frontend"}, web},
		{`name = "*web"`, item{name: "myweb"}, web},
		{"name:web*", web, item{name: "myweb"}},
		{"name:*end", web, item{name: "endless"}},
		{"name:*b-f*", web, api},
		{`name:"web*"`, item{name: "a web* b"}, web},
		{`name:"*"`, item{name: "a*b"}, web},
		{"name != api", web, api},
		{`name != "web*"`, api, web},

		{"state:failed", failed, running},
		{"state = FAILED", failed, running},
		{"state != failed", running, failed},
		{"state:paused", item{state: "Paused"}, running},

		{"code:3", three, five},
		{"code = 3", three, five},
		{"code != 3", five, three},
		{"code < 5", three, five},
		{"code <= 3", three, five},
		{"code > 3", five, three},
		{"code >= 5", five, three},
		{"code = -1", item{code: -1}, item{code: 1}},

		{"at = 2026-11-01", midnight, noon},
		{"at != 2026-11-01", noon, midnight},
		{"at > 2026-11-01", noon, midnight},
		{"at >= \"2026-11-01T12:00:00Z\"", noon, midnight},
		{"at < \"2026-11-01T12:00:00Z\"", midnight, noon},
		{"at <= 2026-11-01", midnight, noon},
		{"at = \"2026-11-01T13:00:00+01:00\"", noon, midnight},

		{"ok:true", item{ok: true}, none},
		{"ok = false", none, item{ok: true}},
		{"ok != TRUE", none, item{ok: true}},

		{"tag:deploy", deploy, none},
		{"tag:deploy", deploy, item{tags: []string{"deployment"}}},
		{"tag:*", deploy, none},

		{"label:com.docker.stack.namespace", shop, flag},
		{"label:beta", flag, shop},
		{"label:*", shop, none},
		{"label.beta:*", flag, shop},
		{"label.com.docker.stack.namespace:SHO", shop, none},
		{"label.com.docker.stack.namespace:s*", shop, item{
			labels: map[string]string{"com.docker.stack.namespace": "myshop"},
		}},
		{"label.com.docker.stack.namespace = shop", shop, flag},
		{"label.com.docker.stack.namespace = \"s*\"", shop, flag},
		{"label.com.docker.stack.namespace != other", shop, flag},
		{"label.com.docker.stack.namespace != shop", item{
			labels: map[string]string{"com.docker.stack.namespace": "x"},
		}, shop},

		{"service:front", web, api},
		{"service:web*", web, item{name: "myweb"}},
		{"service:id-failed", failed, running},
		{"service = web-frontend", web, api},
		{"service = id-failed", failed, running},
		{"service != id-failed", running, failed},
	} {
		t.Run(tt.query, func(t *testing.T) {
			check(t, tt.query, tt.yes, tt.no)
		})
	}
}

// A part of an ID is not a match, or a short word would match at random.
func TestReferenceIDsMatchWhole(t *testing.T) {
	if matches(t, "service:id-", item{name: "web", state: "failed"}) {
		t.Error("part of an ID matches")
	}

	set := NewSet(nil, Field[string]{
		Name: "node", Kind: Ref, Get: func(id string) Value { return RefValue("", id) },
	})

	for _, tt := range []struct {
		query, id string
		want      bool
	}{
		{"node = x1", "x1", true},
		{"node:x", "x1", false},
		{"node:*", "x1", true},
		{"node:*", "", false},
		{`node = "*"`, "x1", false},
	} {
		predicate, err := Compile(tt.query, set)
		if err != nil {
			t.Fatal(err)
		}

		if got := predicate.Match(tt.id); got != tt.want {
			t.Errorf("%q = %v for an unnamed reference to %q", tt.query, got, tt.id)
		}
	}
}

func TestLogic(t *testing.T) {
	webFailed := item{name: "web", state: "failed"}
	apiFailed := item{name: "api", state: "failed"}
	webRunning := item{name: "web", state: "running"}

	check(t, "name:web state:failed", webFailed, webRunning)
	check(t, "name:web AND state:failed", webFailed, apiFailed)
	check(t, "name:web OR state:failed", apiFailed, item{name: "api", state: "running"})
	check(t, "NOT name:web", apiFailed, webFailed)
	check(t, "-name:web", apiFailed, webFailed)
	check(t, "-(name:web state:failed)", webRunning, webFailed)
	check(t, "state:failed name:web OR name:api", apiFailed, webRunning)
}

func TestRefusals(t *testing.T) {
	for _, tt := range []struct {
		query          string
		kind           ErrorKind
		offset, length int
		message        string
	}{
		{"name < b", ErrOperator, 0, 4, `"<"`},
		{"name >= b", ErrOperator, 0, 4, `">="`},
		{"state > failed", ErrOperator, 0, 5, ""},
		{"state:bogus", ErrValue, 6, 5, "running, failed, Paused"},
		{"state = bogus", ErrValue, 8, 5, ""},
		{"code = hello", ErrValue, 7, 5, "whole number"},
		{"code:1.5", ErrValue, 5, 3, ""},
		{"code > x", ErrValue, 7, 1, ""},
		{"at:2026-11-01", ErrOperator, 0, 2, ""},
		{"at > yesterday", ErrValue, 5, 9, "RFC 3339"},
		{"at = 2026-13-01", ErrValue, 5, 10, ""},
		{"ok = yes", ErrValue, 5, 3, "true or false"},
		{"ok:1", ErrValue, 3, 1, ""},
		{"ok > false", ErrOperator, 0, 2, ""},
		{"tag = deploy", ErrOperator, 0, 3, ""},
		{"tag != deploy", ErrOperator, 0, 3, ""},
		{"tag < deploy", ErrOperator, 0, 3, ""},
		{"label = x", ErrOperator, 0, 5, "label.<key>"},
		{"label != x", ErrOperator, 0, 5, ""},
		{"label < x", ErrOperator, 0, 5, ""},
		{"label.a < x", ErrOperator, 0, 7, ""},
		{"service > x", ErrOperator, 0, 7, ""},
		{"staet:failed", ErrUnknownField, 0, 5, `did you mean "state"`},
		{"a staet:failed", ErrUnknownField, 2, 5, `did you mean "state"`},
		{"STATE:failed", ErrUnknownField, 0, 5, `did you mean "state"`},
		{"nginx:1.25", ErrUnknownField, 0, 5, `"nginx:1.25"`},
		{"state.x:failed", ErrUnknownField, 0, 7, ""},
		{"tag.0 = x", ErrUnknownField, 0, 5, ""},
		{"e[0].foo = 42", ErrUnknownField, 0, 8, ""},
		{`regex(name, "x")`, ErrFunction, 0, 5, "regex"},
		{`name = lower(x)`, ErrFunction, 7, 5, "lower"},
		{`size(name) > 3`, ErrFunction, 0, 4, "size"},
		{`NOT(web)`, ErrFunction, 0, 3, "a space after"},
		{"state:(failed OR running)", ErrValue, 6, 19, "one value"},
	} {
		t.Run(tt.query, func(t *testing.T) {
			_, err := Compile(tt.query, testFields())

			failure := wantError(t, err, tt.kind)
			if failure.Offset != tt.offset || failure.Length != tt.length {
				t.Errorf("at %d+%d, want %d+%d",
					failure.Offset, failure.Length, tt.offset, tt.length)
			}

			if !strings.Contains(failure.Message, tt.message) {
				t.Errorf("message %q does not hold %q", failure.Message, tt.message)
			}
		})
	}
}

func TestNoSuggestionForAFarName(t *testing.T) {
	_, err := Compile("xy:1", testFields())

	failure := wantError(t, err, ErrUnknownField)
	if strings.Contains(failure.Message, "did you mean") {
		t.Errorf("message = %q", failure.Message)
	}
}

// Both names are two substitutions away; only one of them is a swap.
func TestTheSuggestionPrefersASwap(t *testing.T) {
	text := func(name string) Field[string] {
		return Field[string]{Name: name, Get: TextValue}
	}

	_, err := Compile("staet:x", NewSet(nil, text("stack"), text("state")))

	failure := wantError(t, err, ErrUnknownField)
	if !strings.Contains(failure.Message, `did you mean "state"`) {
		t.Errorf("message = %q", failure.Message)
	}
}

func TestThreeValued(t *testing.T) {
	gap := item{name: "web", gap: true}

	for input, want := range map[string]bool{
		"tag:deploy":                true,
		"-tag:deploy":               true,
		"label.a != x":              true,
		"name:x":                    false,
		"tag:deploy OR name:x":      true,
		"tag:deploy name:x":         false,
		"-(tag:deploy OR name:web)": false,
		"-(tag:deploy name:x)":      true,
		"-(tag:deploy OR name:x)":   true,
	} {
		if got := matches(t, input, gap); got != want {
			t.Errorf("%q = %v, want %v", input, got, want)
		}
	}
}

func TestFreeText(t *testing.T) {
	both, one := item{name: "Shop-Web"}, item{name: "web"}
	phrase := item{name: "my web shop"}

	check(t, "web shop", both, one)
	check(t, `"web shop"`, phrase, both)
	check(t, "WEB", both, item{name: "api"})
	check(t, "-shop", one, both)

	_, err := Compile("web", NewSet[item](nil))
	_ = wantError(t, err, ErrOperator)
}

func TestEmptyMatchesEverything(t *testing.T) {
	if !matches(t, "", item{}) || !matches(t, "  ", item{}) {
		t.Error("an empty query drops an item")
	}
}

func TestInfo(t *testing.T) {
	info := testFields().Info()

	var got []string
	for _, field := range info {
		got = append(got, fmt.Sprintf("%s %s %v", field.Name, field.Type, field.Values))
	}

	want := "at time []|code number []|label map []|name text []|ok boolean []|" +
		"service reference []|state keyword [running failed Paused]|tag list []"
	if joined := strings.Join(got, "|"); joined != want {
		t.Errorf("Info()\n got %s\nwant %s", joined, want)
	}

	if info[0].Description != "the at" {
		t.Errorf("description = %q", info[0].Description)
	}
}
