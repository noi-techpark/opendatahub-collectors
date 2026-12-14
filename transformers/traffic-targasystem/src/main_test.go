// SPDX-FileCopyrightText: 2026 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/noi-techpark/go-bdp-client/bdplib"
	"github.com/noi-techpark/go-bdp-client/bdpmock"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/rdb"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/tr"
	"github.com/noi-techpark/opendatahub-go-sdk/testsuite"
	"github.com/stretchr/testify/require"
)

// The fixtures are six consecutive prod pushes (3000 transits, 05:33-07:27)
// and the camera register in force at the time.

func loadRaw(t *testing.T, name string) rdb.Raw[string] {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	var r rdb.Raw[string]
	require.NoError(t, json.Unmarshal(b, &r))
	return r
}

func transitFixtures(t *testing.T) []rdb.Raw[string] {
	var out []rdb.Raw[string]
	for i := 1; i <= 6; i++ {
		out = append(out, loadRaw(t, fmt.Sprintf("transit%d.json", i)))
	}
	return out
}

func newTestPipeline(t *testing.T) (*Pipeline, *bdpmock.BdpMock) {
	b := bdpmock.MockFromEnv(bdplib.BdpEnv{BDP_ORIGIN: "Municipality Bolzano"})
	require.NoError(t, syncDataTypes(b))
	return NewPipeline(b, 2*time.Minute, 15*time.Minute), b.(*bdpmock.BdpMock)
}

func feedCameras(t *testing.T, p *Pipeline) {
	t.Helper()
	cam := loadRaw(t, "camera.json")
	require.NoError(t, tr.RawBase64JsonMiddleware[Payload[Camera]](p.HandleCameras)(context.TODO(), &cam))
}

func feedTransits(t *testing.T, p *Pipeline, pushes []rdb.Raw[string]) {
	t.Helper()
	for i := range pushes {
		require.NoError(t, tr.RawBase64JsonMiddleware[Payload[Transit]](p.HandleTransits)(context.TODO(), &pushes[i]))
	}
}

func TestSnapshot(t *testing.T) {
	p, b := newTestPipeline(t)
	feedCameras(t, p)
	feedTransits(t, p, transitFixtures(t))

	req := b.Requests()
	var out bdpmock.BdpMockCalls
	if err := testsuite.LoadOutput(&out, "testdata/out.json"); err != nil {
		t.Logf("No snapshot found, generating testdata/out.json")
		require.NoError(t, testsuite.WriteOutput(req, "testdata/out.json"))
		return
	}
	bdpmock.CompareBdpMockCalls(t, out, req)
}

func TestEveryTransitIsCountedOnce(t *testing.T) {
	p, b := newTestPipeline(t)
	pushes := transitFixtures(t)
	transits := 0
	for _, r := range pushes {
		payload, err := decodeRaw[Transit](r.Rawdata)
		require.NoError(t, err)
		transits += len(payload.Body)
	}
	feedTransits(t, p, pushes)

	written := map[string]int{}
	for _, rec := range accepted(b) {
		if v, ok := rec.value.(int); ok {
			written[rec.dataType] += v
		}
	}
	require.Equal(t, transits, written[dataTypeTransits])
	require.Equal(t, transits, written[dataTypeIn]+written[dataTypeOut], "every transit has a direction")
	require.Equal(t, transits, written[dataTypeItalian]+written[dataTypeForeign]+written[dataTypeUnknown],
		"every transit has a nationality, known or not")
	classes := 0
	for _, c := range vehicleClasses {
		classes += written[classDataType(c)]
	}
	require.Equal(t, transits, classes)
}

func TestRecordsAreAtReceiveTime(t *testing.T) {
	p, b := newTestPipeline(t)
	pushes := transitFixtures(t)
	feedTransits(t, p, pushes[:1])

	for _, rec := range accepted(b) {
		require.Equal(t, pushes[0].Timestamp.UnixMilli(), rec.ts)
	}
}

func TestRedeliveredPushChangesNothing(t *testing.T) {
	p, b := newTestPipeline(t)
	pushes := transitFixtures(t)
	feedTransits(t, p, pushes)
	before := accepted(b)

	feedTransits(t, p, pushes[2:4])
	require.Equal(t, before, accepted(b))
}

func TestCameraRegister(t *testing.T) {
	p, b := newTestPipeline(t)
	feedCameras(t, p)

	syncs := b.Requests().SyncedStations[stationType]
	require.Len(t, syncs, 1)
	require.True(t, syncs[0].SyncState)
	require.False(t, syncs[0].OnlyActivate, "leaving a station out must deactivate it")
	codes := map[string]bdplib.Station{}
	for _, s := range syncs[0].Stations {
		codes[s.Id] = s
	}
	require.Len(t, codes, 23, "cameras with status 0 keep their station")
	require.Equal(t, "Via Merano 14", codes["targasystem:1"].Name)
	require.InDelta(t, 46.494223, codes["targasystem:1"].Latitude, 1e-9)

	status := map[string]any{}
	for _, rec := range accepted(b) {
		require.Equal(t, dataTypeActive, rec.dataType)
		status[rec.station] = rec.value
	}
	require.Len(t, status, 23)
	require.Equal(t, 0, status["targasystem:12"])
	require.Equal(t, 1, status["targasystem:1"])
}

func TestEmptyRegisterLeavesStatesAlone(t *testing.T) {
	p, b := newTestPipeline(t)
	require.NoError(t, p.HandleCameras(context.TODO(), &rdb.Raw[Payload[Camera]]{}))
	require.Empty(t, b.Requests().SyncedStations[stationType])
	require.Empty(t, b.Requests().SyncedData[stationType])
}

func TestUnregisteredCameraGetsAStation(t *testing.T) {
	p, b := newTestPipeline(t)
	feedTransits(t, p, transitFixtures(t)[:1])
	syncs := b.Requests().SyncedStations[stationType]
	require.Len(t, syncs, 1)
	require.True(t, syncs[0].OnlyActivate, "must not deactivate the other stations")
	require.Equal(t, "camera 1", syncs[0].Stations[0].Name)
}

func TestEuroShapeMatchesA22(t *testing.T) {
	pct := euroPct(map[int]int{5: 1, 6: 3, -1: 4})
	require.ElementsMatch(t,
		[]string{"EURO0", "EURO1", "EURO2", "EURO3", "EURO4", "EURO5", "EURO6", "ELECTRIC", "NVALID"},
		keys(pct))
	require.InDelta(t, 0.25, pct["EURO5"], 1e-9)
	require.InDelta(t, 0.75, pct["EURO6"], 1e-9)
	require.Zero(t, pct["ELECTRIC"])
	require.InDelta(t, 4.0, pct["NVALID"], 1e-9, "unknown classes are not valid vehicles")
}

func keys(m map[string]float64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

type acceptedRecord struct {
	station, dataType string
	ts                int64
	value             any
}

// accepted replays the recorded pushes through BDP's rule that a record not
// newer than the latest of its timeseries is dropped, and returns what BDP
// would have stored.
func accepted(b *bdpmock.BdpMock) []acceptedRecord {
	latest := map[[2]string]int64{}
	var out []acceptedRecord
	for _, dm := range b.Requests().SyncedData[stationType] {
		for station, sb := range dm.Branch {
			for dataType, tb := range sb.Branch {
				recs := append([]bdplib.Record{}, tb.Data...)
				sort.Slice(recs, func(i, j int) bool { return recs[i].Timestamp < recs[j].Timestamp })
				for _, r := range recs {
					k := [2]string{station, dataType}
					if l, ok := latest[k]; ok && r.Timestamp <= l {
						continue
					}
					latest[k] = r.Timestamp
					out = append(out, acceptedRecord{station, dataType, r.Timestamp, r.Value})
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.ts != b.ts {
			return a.ts < b.ts
		}
		if a.station != b.station {
			return a.station < b.station
		}
		return a.dataType < b.dataType
	})
	return out
}
