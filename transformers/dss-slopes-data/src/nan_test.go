// SPDX-FileCopyrightText: 2024 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/noi-techpark/opendatahub-go-sdk/clib"
	"github.com/noi-techpark/opendatahub-go-sdk/clib/clibmock"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/rdb"
	"github.com/noi-techpark/opendatahub-go-sdk/testsuite"
	"opendatahub.com/tr-dss-slopes/dto"
	odhmodel "opendatahub.com/tr-dss-slopes/odhmodel"
)

// dss491 is lift dss_491 as the Content API returns it, reused as a slope: the legacy importer
// stored the mountain station latitude as the string "NaN".
const dss491 = `{
  "Id": "dss_491", "Active": true, "SmgActive": true, "OdhActive": true, "Source": "dss",
  "GpsInfo": [
    {"Gpstype": "position", "Altitude": 1747.0, "Latitude": 46.43255655888757, "Longitude": 11.545576088238061, "AltitudeUnitofMeasure": "m"},
    {"Gpstype": "valleystationpoint", "Altitude": 1747.0, "Latitude": 46.43255655888757, "Longitude": 11.545576088238061, "AltitudeUnitofMeasure": "m"},
    {"Gpstype": "mountainstationpoint", "Altitude": 2000.0, "Latitude": "NaN", "Longitude": 11.58910499823775, "AltitudeUnitofMeasure": "m"}
  ],
  "GpsPoints": {
    "position": {"Gpstype": "position", "Latitude": 46.43255655888757, "Longitude": 11.545576088238061},
    "mountainstationpoint": {"Gpstype": "mountainstationpoint", "Latitude": "NaN", "Longitude": 11.58910499823775}
  }
}`

func loadDss491(t *testing.T) odhmodel.ODHActivityPoi {
	t.Helper()
	var poi odhmodel.ODHActivityPoi
	if err := json.Unmarshal([]byte(dss491), &poi); err != nil {
		t.Fatalf("unmarshal dss_491: %v", err)
	}
	if !math.IsNaN(poi.GpsInfo[2].Latitude) {
		t.Fatalf("fixture no longer reproduces the NaN latitude")
	}
	return poi
}

func Test_DropNonFiniteGps_LeavesSharedCopyIntact(t *testing.T) {
	cached := loadDss491(t)
	poi := cached

	dropped := poi.DropNonFiniteGps()

	if len(dropped) != 2 {
		t.Fatalf("dropped = %v, want the mountainstationpoint in GpsInfo and GpsPoints", dropped)
	}
	if _, err := json.Marshal(poi); err != nil {
		t.Fatalf("cleaned POI still does not marshal: %v", err)
	}
	if len(poi.GpsInfo) != 2 || len(poi.GpsPoints) != 1 {
		t.Fatalf("kept %d GpsInfo / %d GpsPoints, want 2 / 1", len(poi.GpsInfo), len(poi.GpsPoints))
	}
	if len(cached.GpsInfo) != 3 || !math.IsNaN(cached.GpsInfo[2].Latitude) || len(cached.GpsPoints) != 2 {
		t.Fatalf("cache entry was modified through the copy")
	}
}

func Test_Transform_DeactivatesSlopeWithNaNCoordinates(t *testing.T) {
	mock := clibmock.NewContentMock()
	contentClient = mock
	geoFiles = stubGeoFiles("testdata/geofile.kml")
	poiCache = clib.NewCache[odhmodel.ODHActivityPoi]()
	poiCache.Set("dss_491", loadDss491(t), 1)

	var raw dto.RawData
	if err := testsuite.LoadInputData(&raw, "testdata/in.json"); err != nil {
		t.Fatalf("failed to load test data: %v", err)
	}
	r := &rdb.Raw[dto.RawData]{Rawdata: raw, Timestamp: time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)}

	if err := Transform(context.TODO(), r); err != nil {
		t.Fatalf("Transform failed: %v", err)
	}

	for _, put := range mock.Calls().Puts {
		if put.ID != "dss_491" {
			continue
		}
		var sent odhmodel.ODHActivityPoi
		if err := json.Unmarshal(put.Payload, &sent); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if sent.Active || len(sent.GpsInfo) != 2 {
			t.Fatalf("sent Active=%v with %d GpsInfo, want inactive with the 2 valid points", sent.Active, len(sent.GpsInfo))
		}
		return
	}
	t.Fatalf("the slope with NaN coordinates was not deactivated")
}
