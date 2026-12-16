// SPDX-FileCopyrightText: 2025 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later
package main

import (
	"encoding/json"
	"encoding/xml"
	"os"
	"os/exec"
	"testing"
	"time"

	"gotest.tools/v3/assert"
)

func loadTestStore(t *testing.T, path string, now time.Time) *Store {
	f, err := os.Open(path)
	assert.NilError(t, err)
	defer f.Close()
	st, err := ParseNetex(f, now)
	assert.NilError(t, err)
	return st
}

func Test_find(t *testing.T) {
	now, _ := time.Parse(time.RFC3339, "2025-12-14T12:00:00+01:00")
	st := loadTestStore(t, "testdata/netex.xml", now)

	journey := st.FindJourney("1853", "2025-12-14")
	assert.Assert(t, journey != nil)
	assert.Assert(t, journey.ID == "it:apb:ServiceJourney:024002B-Pizzin-100-1-36540:38")

	pattern, ok := st.Pattern(journey.PatternRef)
	assert.Assert(t, ok)
	assert.Assert(t, pattern.DestinationDisplayRef != "")

	assert.Assert(t, st.HasLine(journey.LineRef))

	name, ok := st.DestinationDisplayName("it:apb:DestinationDisplay:137")
	assert.Assert(t, ok)
	assert.Assert(t, name == "Caldaro")

	assert.Assert(t, st.FindJourney("1853", "2000-01-01") == nil)
}

func Test_validate(t *testing.T) {
	refTime, _ := time.Parse(time.RFC3339, "2026-02-03T19:45:00.000+01:00")
	st := loadTestStore(t, "testdata/netex.xml", refTime)

	t.Log("reading example.json")
	ex, err := os.ReadFile("testdata/example.json")
	assert.NilError(t, err)
	var dto Dto
	err = json.Unmarshal(ex, &dto)
	assert.NilError(t, err)

	t.Log("converting to SIRI")
	s, err := raw2Siri(refTime, dto, st)
	assert.NilError(t, err)
	assert.Assert(t, len(s.ServiceDelivery.VehicleMonitoringDelivery.VehicleActivity) > 0)

	t.Log("writing SIRI json")
	jsonBytes, err := json.MarshalIndent(s, "", "  ")
	assert.NilError(t, err)
	os.WriteFile("siri.json", jsonBytes, 0644)

	t.Log("writing SIRI xml")
	xmlBytes, err := xml.MarshalIndent(s, "", "  ")
	assert.NilError(t, err)
	os.WriteFile("siri.xml", xmlBytes, 0644)

	t.Log("validating xml")
	if out, err := exec.Command("xmllint", "--noout", "--schema", "testdata/SIRI/xsd/siri.xsd", "siri.xml").CombinedOutput(); err != nil {
		t.Fatalf("xml validation failed:\n %s", out)
	}
}

func Test_download(t *testing.T) {
	st, err := loadNetex(time.Now())
	if err != nil {
		t.Fatal("could not load valid netex", err)
	}
	assert.Assert(t, st.Covers(time.Now()))
}

func Test_covers(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Rome")
	st := &Store{
		validFrom: time.Date(2025, 12, 14, 0, 0, 0, 0, loc),
		validTo:   time.Date(2026, 12, 12, 23, 59, 59, 0, loc),
	}
	assert.Assert(t, st.Covers(time.Date(2026, 12, 12, 12, 0, 0, 0, loc)))
	assert.Assert(t, !st.Covers(time.Date(2026, 12, 13, 0, 30, 0, 0, loc)))
	assert.Assert(t, !(*Store)(nil).Covers(time.Now()))
	assert.Assert(t, !(&Store{}).Covers(time.Now()))
}

// Test_Convert performs an offline SIRI conversion.
func Test_Convert(t *testing.T) {
	// Comment out this skip to run the tool. THis way it isn't run on normal unit testing
	t.SkipNow()
	const (
		netexPath  = "./convert/netex.xml"
		jsonPath   = "./convert/input.json"
		outputPath = "./convert/siri" // written as /tmp/siri.json and /tmp/siri.xml
	)
	refTime := time.Date(2026, 5, 12, 11, 45, 0, 0, time.UTC)

	st := loadTestStore(t, netexPath, refTime)

	jsonBytes, err := os.ReadFile(jsonPath)
	assert.NilError(t, err)
	var dto Dto
	err = json.Unmarshal(jsonBytes, &dto)
	assert.NilError(t, err)

	s, err := raw2Siri(refTime, dto, st)
	assert.NilError(t, err)

	outJSON, err := json.MarshalIndent(s, "", "  ")
	assert.NilError(t, err)
	err = os.WriteFile(outputPath+".json", outJSON, 0644)
	assert.NilError(t, err)

	outXML, err := xml.MarshalIndent(s, "", "  ")
	assert.NilError(t, err)
	err = os.WriteFile(outputPath+".xml", outXML, 0644)
	assert.NilError(t, err)

	t.Logf("written %s.json and %s.xml (%d vehicle activities)", outputPath, outputPath, len(s.ServiceDelivery.VehicleMonitoringDelivery.VehicleActivity))
}
