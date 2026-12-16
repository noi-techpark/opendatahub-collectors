// SPDX-FileCopyrightText: 2024 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package odhmodel

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/noi-techpark/opendatahub-go-sdk/clib"
)

// ── Time helper ───────────────────────────────────────────────────────────────

type FlexibleTime struct {
	time.Time
}

func PtrFlexibleTime(t time.Time) *FlexibleTime {
	ft := FlexibleTime{Time: t}
	return &ft
}

func (ft *FlexibleTime) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), "\"")
	if s == "null" || s == "" || s == "0001-01-01T00:00:00" {
		ft.Time = time.Time{}
		return nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err == nil {
		ft.Time = t
		return nil
	}
	t, err = time.Parse("2006-01-02T15:04:05", s)
	if err == nil {
		ft.Time = t
		return nil
	}
	return err
}

// ── ODHActivityPoi ────────────────────────────────────────────────────────────

type ODHActivityPoi struct {
	Generic

	// Multilingual content
	Detail               map[string]*Detail            `json:"Detail,omitempty"`
	ContactInfos         map[string]interface{}        `json:"ContactInfos"`                               // always emit {}
	AdditionalPoiInfos   map[string]*AdditionalPoiInfo `json:"AdditionalPoiInfos,omitempty" hash:"ignore"` // Categories rebuilt by the API from the tags, Novelty is in Detail.AdditionalText
	AdditionalProperties map[string]interface{}        `json:"AdditionalProperties"`                       // always emit {}
	PoiProperty          map[string]interface{}        `json:"PoiProperty"`                                // always emit {}
	ImageGallery         []ImageGalleryEntry           `json:"ImageGallery,omitempty"`

	// LocationInfo: no omitempty on the field itself so &LocationInfo{} emits
	// {"TvInfo":null,...} not {} — matches old API shape.
	LocationInfo *LocationInfo `json:"LocationInfo,omitempty" hash:"ignore"` // computed by the API from GpsInfo

	// Sync metadata
	SmgActive           bool     `json:"SmgActive"`
	OdhActive           bool     `json:"OdhActive"`
	PublishedOn         []string `json:"PublishedOn"`
	SyncUpdateMode      string   `json:"SyncUpdateMode,omitempty"`
	SyncSourceInterface string   `json:"SyncSourceInterface,omitempty"`

	// Classification
	Type     *string `json:"Type,omitempty"`
	SubType  *string `json:"SubType,omitempty"`
	CustomId string  `json:"CustomId,omitempty"`

	// Numeric fields
	DistanceLength       *float64 `json:"DistanceLength,omitempty"`
	DistanceDuration     *float64 `json:"DistanceDuration,omitempty"`
	AltitudeLowestPoint  *float64 `json:"AltitudeLowestPoint,omitempty"`
	AltitudeHighestPoint *float64 `json:"AltitudeHighestPoint,omitempty"`
	AltitudeDifference   *float64 `json:"AltitudeDifference,omitempty"`
	AltitudeSumUp        *float64 `json:"AltitudeSumUp,omitempty"`
	AltitudeSumDown      *float64 `json:"AltitudeSumDown,omitempty"`

	// FIX: *bool — nil serializes as null (old API has null for slopes, not false)
	BikeTransport *bool  `json:"BikeTransport"`
	Number        string `json:"Number"`

	// Nullable flags — old API has these as null, not set by DSS importer
	WayNumber        *string  `json:"WayNumber,omitempty"`
	Difficulty       *string  `json:"Difficulty,omitempty"`
	Ratings          *Ratings `json:"Ratings,omitempty"`
	Exposition       *string  `json:"Exposition,omitempty"`
	IsOpen           bool     `json:"IsOpen"`
	IsPrepared       *bool    `json:"IsPrepared,omitempty"`
	IsWithLigth      *bool    `json:"IsWithLigth,omitempty"` // ODH typo — preserved
	HasRentals       *bool    `json:"HasRentals,omitempty"`
	RunToValley      *bool    `json:"RunToValley,omitempty"`
	FeetClimb        *bool    `json:"FeetClimb,omitempty"`
	LiftAvailable    *bool    `json:"LiftAvailable,omitempty"`
	Highlight        *bool    `json:"Highlight,omitempty"`
	CopyrightChecked *bool    `json:"CopyrightChecked,omitempty"`
	HasFreeEntrance  *bool    `json:"HasFreeEntrance,omitempty"`

	// GPS
	GpsTrack  []GpsTrack          `json:"GpsTrack"`
	GpsPoints map[string]*GpsInfo `json:"GpsPoints,omitempty"`

	// Schedule
	OperationSchedule []OperationSchedule `json:"OperationSchedule"`
}

// ── Generic ───────────────────────────────────────────────────────────────────

type Generic struct {
	ID          *string                      `json:"Id,omitempty"`
	Shortname   *string                      `json:"Shortname,omitempty"`
	Active      bool                         `json:"Active"`
	Source      *string                      `json:"Source,omitempty"`
	FirstImport *FlexibleTime                `json:"FirstImport,omitempty"`
	LastChange  *FlexibleTime                `json:"LastChange,omitempty" hash:"ignore"` // overwritten by the API on every save
	HasLanguage []string                     `json:"HasLanguage,omitempty"`
	Mapping     map[string]map[string]string `json:"Mapping,omitempty"`
	TagIds      []string                     `json:"TagIds,omitempty"`
	SmgTags     []string                     `json:"SmgTags,omitempty"`
	GpsInfo     []GpsInfo                    `json:"GpsInfo"`
	LicenseInfo *LicenseInfo                 `json:"LicenseInfo,omitempty"`
}

// ── Supporting types ──────────────────────────────────────────────────────────

type LicenseInfo struct {
	Author        string `json:"Author"`
	License       string `json:"License"`
	ClosedData    bool   `json:"ClosedData"`
	LicenseHolder string `json:"LicenseHolder" hash:"ignore"` // assigned by the API
}

// GpsInfo matches the full ODH shape.
// The API returns Latitude and Longitude as strings; custom unmarshaling converts them to floats.
type GpsInfo struct {
	Default               *bool    `json:"Default,omitempty"`
	Gpstype               string   `json:"Gpstype"`
	Altitude              *float64 `json:"Altitude,omitempty"`
	Geometry              *string  `json:"Geometry,omitempty"`
	Latitude              float64  `json:"Latitude"`
	Longitude             float64  `json:"Longitude"`
	AltitudeUnitofMeasure string   `json:"AltitudeUnitofMeasure,omitempty"`
}

// UnmarshalJSON handles the case where Latitude and Longitude come from the API as strings.
func (g *GpsInfo) UnmarshalJSON(b []byte) error {
	var raw struct {
		Default               *bool       `json:"Default"`
		Gpstype               string      `json:"Gpstype"`
		Altitude              *float64    `json:"Altitude"`
		Geometry              *string     `json:"Geometry"`
		Latitude              interface{} `json:"Latitude"`  // Can be string or float
		Longitude             interface{} `json:"Longitude"` // Can be string or float
		AltitudeUnitofMeasure string      `json:"AltitudeUnitofMeasure"`
	}

	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}

	g.Default = raw.Default
	g.Gpstype = raw.Gpstype
	g.Altitude = raw.Altitude
	g.Geometry = raw.Geometry
	g.AltitudeUnitofMeasure = raw.AltitudeUnitofMeasure

	// Convert latitude from interface{} (can be string or float64)
	switch v := raw.Latitude.(type) {
	case string:
		lat, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fmt.Errorf("invalid latitude: %v", err)
		}
		g.Latitude = lat
	case float64:
		g.Latitude = v
	case nil:
		g.Latitude = 0
	default:
		return fmt.Errorf("latitude has unexpected type: %T", v)
	}

	// Convert longitude from interface{} (can be string or float64)
	switch v := raw.Longitude.(type) {
	case string:
		lon, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fmt.Errorf("invalid longitude: %v", err)
		}
		g.Longitude = lon
	case float64:
		g.Longitude = v
	case nil:
		g.Longitude = 0
	default:
		return fmt.Errorf("longitude has unexpected type: %T", v)
	}

	return nil
}

// GpsTrack matches old API — a slice of track objects.
type GpsTrack struct {
	Id           *string                `json:"Id"`
	Type         string                 `json:"Type"`
	Format       string                 `json:"Format"`
	GpxTrackUrl  string                 `json:"GpxTrackUrl"`
	GpxTrackDesc map[string]interface{} `json:"GpxTrackDesc"`
}

// OperationSchedule — OperationscheduleName has lowercase 's' matching old API exactly.
type OperationSchedule struct {
	Stop                  string                  `json:"Stop,omitempty"`
	Type                  string                  `json:"Type,omitempty"`
	Start                 string                  `json:"Start,omitempty"`
	OperationScheduleTime []OperationScheduleTime `json:"OperationScheduleTime"`
	OperationscheduleName map[string]string       `json:"OperationscheduleName"` // lowercase 's' — ODH API shape
}

// OperationScheduleTime includes all fields from old API including ODH typos.
type OperationScheduleTime struct {
	End       string `json:"End"`
	Start     string `json:"Start"`
	State     int    `json:"State"`
	Friday    bool   `json:"Friday"`
	Monday    bool   `json:"Monday"`
	Sunday    bool   `json:"Sunday"`
	Tuesday   bool   `json:"Tuesday"`
	Saturday  bool   `json:"Saturday"`
	Thursday  bool   `json:"Thursday"`
	Timecode  int    `json:"Timecode"`
	Thuresday bool   `json:"Thuresday"` // ODH typo — preserved
	Wednesday bool   `json:"Wednesday"`
}

// Detail extends clib.DetailGeneric with AdditionalText, which the SDK type lacks.
type Detail struct {
	clib.DetailGeneric
	AdditionalText *string `json:"AdditionalText,omitempty"`
}

// AdditionalPoiInfo holds per-language category classification.
type AdditionalPoiInfo struct {
	Novelty    string   `json:"Novelty"`
	PoiType    *string  `json:"PoiType"`
	SubType    *string  `json:"SubType"`
	Language   string   `json:"Language"`
	MainType   *string  `json:"MainType"`
	Categories []string `json:"Categories"`
}

type ImageGalleryEntry struct {
	ImageUrl    string `json:"ImageUrl"`
	ImageName   string `json:"ImageName,omitempty"`
	IsInGallery bool   `json:"IsInGallery"`
}

// Ratings holds difficulty and other numeric ratings.
// C# parser sets Ratings.Difficulty = parseddifficulty alongside the Difficulty field.
type Ratings struct {
	Stamina    *string `json:"Stamina,omitempty"`
	Landscape  *string `json:"Landscape,omitempty"`
	Technique  *string `json:"Technique,omitempty"`
	Difficulty *string `json:"Difficulty,omitempty"`
	Experience *string `json:"Experience,omitempty"`
}

// LocationInfo is set by the ODH pipeline from GpsInfo — transformer emits it empty.
// Sub-fields have NO omitempty so &LocationInfo{} produces:
// {"TvInfo":null,"AreaInfo":null,...} not {} — matches old API.
type LocationInfo struct {
	TvInfo           *LocationRef `json:"TvInfo"`
	AreaInfo         *LocationRef `json:"AreaInfo"`
	RegionInfo       *LocationRef `json:"RegionInfo"`
	DistrictInfo     *LocationRef `json:"DistrictInfo"`
	MunicipalityInfo *LocationRef `json:"MunicipalityInfo"`
}

type LocationRef struct {
	Id   string            `json:"Id,omitempty"`
	Name map[string]string `json:"Name,omitempty"`
	Self string            `json:"Self,omitempty"`
}

// DropNonFiniteGps removes the GPS points whose coordinates are NaN or Inf and
// returns their types. The API holds some as the string "NaN" (written by the
// legacy importer); they parse into floats encoding/json refuses to write back.
// It builds a new slice and map, so a copy sharing them (e.g. a cache entry)
// is left untouched.
func (p *ODHActivityPoi) DropNonFiniteGps() []string {
	var dropped []string
	kept := make([]GpsInfo, 0, len(p.Generic.GpsInfo))
	for _, g := range p.Generic.GpsInfo {
		if g.finite() {
			kept = append(kept, g)
		} else {
			dropped = append(dropped, g.Gpstype)
		}
	}
	points := make(map[string]*GpsInfo, len(p.GpsPoints))
	for k, g := range p.GpsPoints {
		if g == nil || g.finite() {
			points[k] = g
		} else {
			dropped = append(dropped, k)
		}
	}
	if len(dropped) == 0 {
		return nil
	}
	p.Generic.GpsInfo = kept
	if p.GpsPoints != nil {
		p.GpsPoints = points
	}
	return dropped
}

func (g GpsInfo) finite() bool {
	for _, v := range []float64{g.Latitude, g.Longitude} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return g.Altitude == nil || !(math.IsNaN(*g.Altitude) || math.IsInf(*g.Altitude, 0))
}
