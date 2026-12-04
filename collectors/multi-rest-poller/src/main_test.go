// SPDX-FileCopyrightText: 2024 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The jsonpath library dereferences a nil pointer and panics when an indexed or
// wildcard selector meets a JSON null. jsonPathLookup must return an error instead.
func TestEmptyResposeJsonPath(t *testing.T) {
	val, err := jsonPathLookup(map[string]any{
		"FreePlaces": nil,
	}, "$.FreePlaces[*]")
	if !errors.Is(err, errJSONPathPanic) {
		t.Fatalf("err = %v, want errJSONPathPanic", err)
	}
	if val != nil {
		t.Fatalf("val = %v, want nil", val)
	}
}

func TestExtractDataNullIsNoData(t *testing.T) {
	for _, selector := range []string{"$.FreePlaces[*]", "$.FreePlaces[0]"} {
		val, err := extractData([]byte(`{"FreePlaces": null}`), "json", selector)
		if err != nil || val != nil {
			t.Errorf("%s: got (%v, %v), want (nil, nil)", selector, val, err)
		}
	}
	if existsData([]byte(`{"next": null}`), "json", "$.next[0]") {
		t.Error("existsData on a null value should be false")
	}
}

func TestExtractDataUnchanged(t *testing.T) {
	val, err := extractData([]byte(`{"FreePlaces": [{"n": 1}, {"n": 2}]}`), "json", "$.FreePlaces[*]")
	if err != nil {
		t.Fatal(err)
	}
	if list, ok := val.([]interface{}); !ok || len(list) != 2 {
		t.Errorf("val = %v, want a list of 2", val)
	}

	// An index past the end was already treated as no data.
	val, err = extractData([]byte(`{"FreePlaces": []}`), "json", "$.FreePlaces[0]")
	if err != nil || val != nil {
		t.Errorf("index out of range: got (%v, %v), want (nil, nil)", val, err)
	}

	// A missing key is still an error.
	if _, err := extractData([]byte(`{}`), "json", "$.FreePlaces[*]"); err == nil {
		t.Error("missing key: want an error")
	}
}

// Mirrors the parking configs: a nested call whose response has "FreePlaces": null.
func TestNestedCallWithNullResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/facilities":
			fmt.Fprint(w, `{"Facilities": [{"Id": 1}, {"Id": 2}]}`)
		case "/freeplaces/1":
			fmt.Fprint(w, `{"FreePlaces": null}`)
		case "/freeplaces/2":
			fmt.Fprint(w, `{"FreePlaces": [{"Free": 5}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	config := CallConfig{
		URL:              srv.URL + "/facilities",
		Method:           "GET",
		DataSelector:     "$.Facilities",
		DataSelectorType: "json",
		NestedCalls: []CallConfig{{
			URL:               srv.URL + "/freeplaces/%v",
			Method:            "GET",
			ParamSelectorType: "json",
			ParamSelectors:    []string{"$.Id"},
			DataSelector:      "$.FreePlaces[*]",
			DataSelectorType:  "json",
			DataDestination:   "FreePlaces",
		}},
	}

	result, _, err := getTree(config, config.Method, config.URL, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	facilities, ok := result.([]interface{})
	if !ok || len(facilities) != 2 {
		t.Fatalf("result = %v, want 2 facilities", result)
	}
	if fp := facilities[0].(map[string]interface{})["FreePlaces"]; fp != nil {
		t.Errorf("facility 1 FreePlaces = %v, want nil", fp)
	}
	if fp, ok := facilities[1].(map[string]interface{})["FreePlaces"].([]interface{}); !ok || len(fp) != 1 {
		t.Errorf("facility 2 FreePlaces = %v, want 1 entry", facilities[1])
	}
}

// A null where a nested call expects its URL parameter is reported as an error, not a panic.
func TestNestedCallParamOnNull(t *testing.T) {
	config := CallConfig{NestedCalls: []CallConfig{{
		URL:            "http://unused/%v",
		ParamSelectors: []string{"$.Ids[0]"},
	}}}
	data := map[string]any{"Ids": nil}
	err := handleNestedCalls(config, &data)
	if err == nil || !strings.Contains(err.Error(), errJSONPathPanic.Error()) {
		t.Errorf("err = %v, want an error mentioning %q", err, errJSONPathPanic)
	}
}
