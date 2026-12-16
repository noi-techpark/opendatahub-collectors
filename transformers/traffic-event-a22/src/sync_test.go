// SPDX-FileCopyrightText: 2024 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/noi-techpark/opendatahub-go-sdk/clib"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/rdb"
	"gotest.tools/v3/assert"
	"opendatahub.com/tr-traffic-event-a22/dto"
	odhContentModel "opendatahub.com/tr-traffic-event-a22/odh-content-model"
)

// fakeContent stores what the API holds (including what the active-only cache
// load skips) and can fail bulk writes, to drive the insert/update decision.
type fakeContent struct {
	stored  map[string]odhContentModel.Announcement
	written [][]odhContentModel.Announcement
	failPut bool
}

func (f *fakeContent) Get(_ context.Context, _ string, params map[string]string, out interface{}) error {
	var items []odhContentModel.Announcement
	for _, id := range strings.Split(params["idlist"], ",") {
		if a, ok := f.stored[id]; ok {
			items = append(items, a)
		}
	}
	b, _ := json.Marshal(map[string]any{"Items": items, "TotalResults": len(items), "TotalPages": 1})
	return json.Unmarshal(b, out)
}
func (f *fakeContent) Post(context.Context, string, map[string]string, interface{}) error { return nil }
func (f *fakeContent) Put(context.Context, string, string, interface{}) error             { return nil }
func (f *fakeContent) PutMultiple(_ context.Context, _ string, payload interface{}) error {
	f.written = append(f.written, payload.([]odhContentModel.Announcement))
	if f.failPut {
		return errors.New("API request failed with status 400")
	}
	return nil
}

var syncTime = time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)

func setup(t *testing.T, stored ...odhContentModel.Announcement) *fakeContent {
	t.Helper()
	var err error
	tags, err = clib.ReadTagDefs("../resources/tags.json")
	assert.NilError(t, err)
	f := &fakeContent{stored: map[string]odhContentModel.Announcement{}}
	for _, a := range stored {
		f.stored[*a.ID] = a
	}
	contentClient = f
	annCache = clib.NewCache[odhContentModel.Announcement]()
	return f
}

func event(id int64) dto.A22Event {
	return dto.A22Event{
		Id: id, Idtipoevento: 25, Idsottotipoevento: 46, Autostrada: "A22", Iddirezione: 3,
		DataInizio: "/Date(1306173540000+0200)/", LatInizio: 46.07, LonInizio: 11.10, LatFine: 46.07, LonFine: 11.10,
	}
}

func run(t *testing.T, events ...dto.A22Event) error {
	t.Helper()
	return Transform(context.Background(), &rdb.Raw[[]dto.A22Event]{Rawdata: events, Timestamp: syncTime})
}

func mapped(t *testing.T, e dto.A22Event) odhContentModel.Announcement {
	t.Helper()
	a, err := MapA22EventToAnnouncement(tags, e, generateID(e))
	assert.NilError(t, err)
	a.Mapping.ProviderA22.SyncTime = syncTime.Add(-time.Hour)
	return a
}

func Test_FailedWriteLeavesCacheSoNextRunResends(t *testing.T) {
	f := setup(t)
	f.failPut = true

	assert.ErrorContains(t, run(t, event(1)), "failed to update announcements")
	_, cached := annCache.Get(generateID(event(1)))
	assert.Assert(t, !cached)

	f.failPut = false
	assert.NilError(t, run(t, event(1)))
	assert.Equal(t, len(f.written), 2)
	_, cached = annCache.Get(generateID(event(1)))
	assert.Assert(t, cached)
}

func Test_UnchangedEventIsNotWrittenAgain(t *testing.T) {
	f := setup(t)
	assert.NilError(t, run(t, event(1)))
	assert.NilError(t, run(t, event(1)))
	assert.Equal(t, len(f.written), 1)
}

func written(f *fakeContent, id string) *odhContentModel.Announcement {
	for _, batch := range f.written {
		for i := range batch {
			if *batch[i].ID == id {
				return &batch[i]
			}
		}
	}
	return nil
}

func Test_EndedEventIsClosedAndDroppedAfterWrite(t *testing.T) {
	f := setup(t)
	open := mapped(t, event(1))
	annCache.Set(*open.ID, open, 1)

	assert.NilError(t, run(t, event(2)))

	closed := written(f, *open.ID)
	assert.Assert(t, closed != nil)
	assert.Equal(t, *closed.EndTime, syncTime)
	_, cached := annCache.Get(*open.ID)
	assert.Assert(t, !cached)
}

func Test_FailedEndKeepsEventForRetry(t *testing.T) {
	f := setup(t)
	f.failPut = true
	open := mapped(t, event(1))
	annCache.Set(*open.ID, open, 1)

	assert.Assert(t, run(t, event(2)) != nil)

	_, cached := annCache.Get(*open.ID)
	assert.Assert(t, cached)
}

func Test_ReappearingEndedEventKeepsItsStartTime(t *testing.T) {
	ended := mapped(t, event(1))
	firstSeen := time.Date(2025, 12, 1, 8, 0, 0, 0, time.UTC)
	ended.StartTime = &firstSeen
	endTime := syncTime.Add(-2 * time.Hour)
	ended.EndTime = &endTime
	f := setup(t, ended)

	assert.NilError(t, run(t, event(1)))

	assert.Equal(t, len(f.written), 1)
	assert.Equal(t, *f.written[0][0].StartTime, firstSeen)
	assert.Assert(t, f.written[0][0].EndTime == nil)
}

func Test_EventThatFailsToMapIsNotEnded(t *testing.T) {
	f := setup(t)
	open := mapped(t, event(1))
	annCache.Set(*open.ID, open, 1)
	broken := event(1)
	bad := "not a date"
	broken.DataFine = &bad

	assert.NilError(t, run(t, broken))

	assert.Equal(t, len(f.written), 0)
	_, cached := annCache.Get(*open.ID)
	assert.Assert(t, cached)
}

func Test_AlreadyEndedCacheEntryIsNotClosedAgain(t *testing.T) {
	f := setup(t)
	ended := mapped(t, event(1))
	endTime := ended.Mapping.ProviderA22.SyncTime.Add(-time.Minute)
	ended.EndTime = &endTime
	annCache.Set(*ended.ID, ended, 1)

	assert.NilError(t, run(t, event(2)))

	assert.Assert(t, written(f, *ended.ID) == nil)
	_, cached := annCache.Get(*ended.ID)
	assert.Assert(t, !cached, "a non-open entry is dropped instead of kept until restart")
}

func Test_EmptyBatchClosesNothing(t *testing.T) {
	f := setup(t)
	open := mapped(t, event(1))
	annCache.Set(*open.ID, open, 1)

	assert.NilError(t, run(t))

	assert.Equal(t, len(f.written), 0)
	_, cached := annCache.Get(*open.ID)
	assert.Assert(t, cached)
}

func Test_LoadFilterKeepsOnlyPossiblyOpenAnnouncements(t *testing.T) {
	got := loadFilter(time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC))
	assert.Equal(t, got, `and(isnotnull(Mapping.ProviderA22.Id),or(isnull(EndTime),gt(EndTime,"2026-11-16T10:00:00")))`)
}
