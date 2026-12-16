// SPDX-FileCopyrightText: 2024 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/noi-techpark/opendatahub-go-sdk/clib"
	odhmodel "opendatahub.com/momentus-events/odh-content-model"
)

// apiFake holds what the Content API stores and answers like it: PUT on a
// missing id and POST on an existing one fail with the API's sentinel errors.
type apiFake struct {
	stored map[string]odhmodel.EventLinked
	hidden map[string]bool
	calls  []string
}

func (f *apiFake) Get(_ context.Context, _ string, params map[string]string, out interface{}) error {
	var items []odhmodel.EventLinked
	for _, id := range strings.Split(params["idlist"], ",") {
		if e, ok := f.stored[id]; ok && !f.hidden[id] {
			items = append(items, e)
		}
	}
	b, _ := json.Marshal(map[string]any{"Items": items, "TotalResults": len(items), "TotalPages": 1})
	return json.Unmarshal(b, out)
}
func (f *apiFake) Post(_ context.Context, _ string, _ map[string]string, payload interface{}) error {
	ev := payload.(*odhmodel.EventLinked)
	f.calls = append(f.calls, "POST "+ev.Id)
	if _, ok := f.stored[ev.Id]; ok {
		return clib.ErrAlreadyExists
	}
	f.stored[ev.Id] = *ev
	return nil
}
func (f *apiFake) Put(_ context.Context, _ string, id string, payload interface{}) error {
	f.calls = append(f.calls, "PUT "+id)
	if _, ok := f.stored[id]; !ok {
		return clib.ErrNoDataToUpdate
	}
	f.stored[id] = *payload.(*odhmodel.EventLinked)
	return nil
}
func (f *apiFake) PutMultiple(context.Context, string, interface{}) error { return nil }

func newEvent(t *testing.T, id string) MomentusEvent {
	t.Helper()
	raw, err := os.ReadFile("./testdata/in_full.json")
	if err != nil {
		t.Fatalf("read in_full.json: %v", err)
	}
	var e MomentusEvent
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatalf("unmarshal in_full.json: %v", err)
	}
	e.Id = id
	return e
}

func writeOnce(t *testing.T, f *apiFake, e MomentusEvent) {
	t.Helper()
	tr := &Transformer{contentClient: f, venuesCache: map[string]*ODHVenue{}}
	cache := clib.NewCache[odhmodel.EventLinked]()
	if err := resolveEvents(context.Background(), tr, cache, e); err != nil {
		t.Fatalf("resolveEvents: %v", err)
	}
	ev := ParseMomentusEvent(e, nil, nil)
	if ev == nil {
		t.Fatal("parser dropped the test event")
	}
	_, known := cache.Get(ev.Id)
	if err := writeEvent(context.Background(), tr, ev, known); err != nil {
		t.Fatalf("writeEvent: %v", err)
	}
}

func assertCalls(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", got, want)
	}
}

func TestNewEventIsCreatedWithoutProbingPut(t *testing.T) {
	f := &apiFake{stored: map[string]odhmodel.EventLinked{}}
	writeOnce(t, f, newEvent(t, "1"))
	assertCalls(t, f.calls, "POST urn:event:momentus:1")
}

func TestInactiveEventSkippedByTheLoadIsUpdated(t *testing.T) {
	f := &apiFake{stored: map[string]odhmodel.EventLinked{
		"urn:event:momentus:1": {Id: "urn:event:momentus:1", Active: false},
	}}
	writeOnce(t, f, newEvent(t, "1"))
	assertCalls(t, f.calls, "PUT urn:event:momentus:1")
}

func TestEventHiddenFromLookupFallsBackToPut(t *testing.T) {
	f := &apiFake{
		stored: map[string]odhmodel.EventLinked{"urn:event:momentus:1": {Id: "urn:event:momentus:1"}},
		hidden: map[string]bool{"urn:event:momentus:1": true},
	}
	writeOnce(t, f, newEvent(t, "1"))
	assertCalls(t, f.calls, "POST urn:event:momentus:1", "PUT urn:event:momentus:1")
}

func TestKnownEventRemovedMeanwhileIsCreated(t *testing.T) {
	f := &apiFake{stored: map[string]odhmodel.EventLinked{}}
	tr := &Transformer{contentClient: f}
	ev := &odhmodel.EventLinked{Id: "urn:event:momentus:1"}
	if err := writeEvent(context.Background(), tr, ev, true); err != nil {
		t.Fatalf("writeEvent: %v", err)
	}
	assertCalls(t, f.calls, "PUT urn:event:momentus:1", "POST urn:event:momentus:1")
}

func TestDeactivationToleratesEventAlreadyGone(t *testing.T) {
	f := &apiFake{stored: map[string]odhmodel.EventLinked{}}
	tr := &Transformer{contentClient: f}
	future := time.Now().AddDate(0, 0, 10).Format("2006-01-02") + "T10:00:00"
	cache := clib.NewCache[odhmodel.EventLinked]()
	cache.Set("urn:event:momentus:gone", odhmodel.EventLinked{Id: "urn:event:momentus:gone", Active: true, DateEnd: future}, 0)

	if err := deactivateMissingEvents(context.Background(), tr, cache, map[string]bool{}); err != nil {
		t.Fatalf("deactivating an event the API no longer holds must not fail the message: %v", err)
	}
	assertCalls(t, f.calls, "PUT urn:event:momentus:gone")
}

func TestCrawlWindowStartIsYesterdayUTC(t *testing.T) {
	got := crawlWindowStart(time.Date(2026, 12, 16, 0, 30, 0, 0, time.FixedZone("CET", 3600)))
	if want := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("crawlWindowStart = %s, want %s", got, want)
	}
}
