// SPDX-FileCopyrightText: 2026 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"time"

	"github.com/noi-techpark/go-bdp-client/bdplib"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/rdb"
	"github.com/noi-techpark/opendatahub-go-sdk/tel/logger"
)

const (
	stationType = "TrafficSensor"
	codePrefix  = "targasystem"

	dataTypeActive   = "is_active"
	dataTypeTransits = "total-transits nr"
	dataTypeIn       = "total-transits-IN"
	dataTypeOut      = "total-transits-OUT"
	dataTypeItalian  = "total-transits-italian"
	dataTypeForeign  = "total-transits-foreign"
	dataTypeUnknown  = "total-transits-unknown-nationality"
	dataTypeEuro     = "EURO Category Pct"
)

type vehicleClass struct {
	ID         int
	Name       string
	SourceName string
}

// vehicleClasses is the provider's class_id legend.
var vehicleClasses = []vehicleClass{
	{1, "undefined", "NON DEFINITO"},
	{2, "car", "AUTOVETTURA"},
	{3, "bus", "AUTOBUS"},
	{4, "light-truck", "CAMION LEGGERO (75q)"},
	{5, "heavy-truck", "CAMION PESANTE (120q)"},
	{6, "motorcycle", "MOTOVEICOLO"},
	{7, "three-wheeled-van", "MOTOFURGONE"},
	{8, "moped", "CICLOMOTORE"},
	{9, "trailer", "RIMORCHIO"},
	{10, "van", "VAN"},
}

const classUndefined = 1

// classOf maps a class_id outside the legend to the undefined class. The
// provider confirmed 0, which it sends instead of 1, means undefined too.
func classOf(id int) int {
	if id < 1 || id > len(vehicleClasses) {
		return classUndefined
	}
	return id
}

func classDataType(c vehicleClass) string {
	return "total-transits-" + c.Name
}

// The euro keys and value shape follow the A22 elaboration's "EURO Category
// Pct": the share of each class among vehicles with a known class, and NVALID
// the number of those vehicles. The provider has no electric class, so
// ELECTRIC is always 0.
var euroKeys = []string{"EURO0", "EURO1", "EURO2", "EURO3", "EURO4", "EURO5", "EURO6"}

const (
	euroElectric = "ELECTRIC"
	euroNValid   = "NVALID"
)

func euroPct(counts map[int]int) map[string]float64 {
	pct := map[string]float64{euroElectric: 0, euroNValid: 0}
	valid := 0
	for i, k := range euroKeys {
		pct[k] = 0
		valid += counts[i]
	}
	if valid == 0 {
		return pct
	}
	for i, k := range euroKeys {
		pct[k] = float64(counts[i]) / float64(valid)
	}
	pct[euroNValid] = float64(valid)
	return pct
}

// The existing types are repeated verbatim so a sync does not rewrite them.
func dataTypes() []bdplib.DataType {
	dts := []bdplib.DataType{
		bdplib.CreateDataType(dataTypeActive, "", "Whether the sensor is active: 1 active, 0 not active", "Instantaneous"),
		bdplib.CreateDataType(dataTypeTransits, "", "Total number of vehicles passing through the sensor", "Instantaneous"),
		bdplib.CreateDataType(dataTypeIn, "", "Number of vehicles passing through the sensor in direction IN", "Instantaneous"),
		bdplib.CreateDataType(dataTypeOut, "", "Number of vehicles passing through the sensor in direction OUT", "Instantaneous"),
		bdplib.CreateDataType(dataTypeItalian, "", "Number of vehicles with an Italian license plate passing through the sensor", "Instantaneous"),
		bdplib.CreateDataType(dataTypeForeign, "", "Number of vehicles with a foreign license plate passing through the sensor", "Instantaneous"),
		bdplib.CreateDataType(dataTypeUnknown, "", "Number of vehicles whose license plate nationality could not be read passing through the sensor", "Instantaneous"),
		bdplib.CreateDataType(dataTypeEuro, "%", "Euro emission standards distribution", "Mean"),
	}
	for _, c := range vehicleClasses {
		dts = append(dts, bdplib.CreateDataType(classDataType(c), "",
			fmt.Sprintf("Number of vehicles of class %s (%s) passing through the sensor", c.Name, c.SourceName), "Instantaneous"))
	}
	return dts
}

func syncDataTypes(b bdplib.Bdp) error {
	return b.SyncDataTypes(dataTypes())
}

// counts is what one push reports for one camera.
type counts struct {
	Total   int
	In, Out int
	Italian int
	Foreign int
	Unknown int
	Class   map[int]int // by vehicleClass id
	Euro    map[int]int // by provider euro class
}

func (c *counts) add(t Transit) {
	c.Total++
	switch t.Dir {
	case "IN":
		c.In++
	case "OUT":
		c.Out++
	}
	switch t.Nazione {
	case "ITA":
		c.Italian++
	case "", "XX":
		c.Unknown++
	default:
		c.Foreign++
	}
	c.Class[classOf(t.ClassID)]++
	c.Euro[t.Euro]++
}

// countByCamera counts a push's transits per camera.
func countByCamera(body []Transit) map[int]*counts {
	out := map[int]*counts{}
	for _, t := range body {
		c, ok := out[t.CamID]
		if !ok {
			c = &counts{Class: map[int]int{}, Euro: map[int]int{}}
			out[t.CamID] = c
		}
		c.add(t)
	}
	return out
}

// Pipeline holds the camera register, shared by the two queue handlers.
type Pipeline struct {
	mu            sync.Mutex
	bdp           bdplib.Bdp
	transitPeriod uint64
	cameraPeriod  uint64

	cameras map[int]Camera
	synced  map[int]bool
}

func NewPipeline(b bdplib.Bdp, transitPeriod, cameraPeriod time.Duration) *Pipeline {
	return &Pipeline{
		bdp:           b,
		transitPeriod: uint64(transitPeriod / time.Second),
		cameraPeriod:  uint64(cameraPeriod / time.Second),
		cameras:       map[int]Camera{},
		synced:        map[int]bool{},
	}
}

func stationCode(cam int) string {
	return fmt.Sprintf("%s:%d", codePrefix, cam)
}

func (p *Pipeline) station(cam int) bdplib.Station {
	c, known := p.cameras[cam]
	name := c.Desc
	if !known || name == "" {
		name = fmt.Sprintf("camera %d", cam)
	}
	st := bdplib.CreateStation(stationCode(cam), name, stationType, c.Lat, c.Lon, p.bdp.GetOrigin())
	st.MetaData = map[string]any{"camera_id": cam}
	return st
}

func (p *Pipeline) stations(cams []int) []bdplib.Station {
	sort.Ints(cams)
	out := make([]bdplib.Station, 0, len(cams))
	for _, c := range cams {
		out = append(out, p.station(c))
	}
	return out
}

// HandleCameras applies a camera register push and records each camera's
// status.
func (p *Pipeline) HandleCameras(ctx context.Context, raw *rdb.Raw[Payload[Camera]]) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.applyCameras(ctx, raw.Rawdata.Body); err != nil {
		return err
	}
	if len(raw.Rawdata.Body) == 0 {
		return nil
	}
	dm := p.bdp.CreateDataMap()
	ts := raw.Timestamp.UnixMilli()
	for _, c := range raw.Rawdata.Body {
		dm.AddRecord(stationCode(c.CamID), dataTypeActive, bdplib.CreateRecord(ts, c.Status, p.cameraPeriod))
	}
	if err := p.bdp.PushData(stationType, dm); err != nil {
		return fmt.Errorf("failed pushing camera status: %w", err)
	}
	return nil
}

// applyCameras makes the origin's stations match the register: every camera
// listed has an active station, every other station is deactivated. A camera's
// status is a measurement, not the station's state.
func (p *Pipeline) applyCameras(ctx context.Context, body []Camera) error {
	next := make(map[int]Camera, len(body))
	cams := make([]int, 0, len(body))
	for _, c := range body {
		next[c.CamID] = c
		cams = append(cams, c.CamID)
	}
	if !reflect.DeepEqual(next, p.cameras) {
		logger.Get(ctx).Info("camera register changed", "cameras", len(next))
	}
	p.cameras = next
	if len(cams) == 0 {
		// An empty list would deactivate the whole origin.
		logger.Get(ctx).Warn("camera register is empty, station states left unchanged")
		return nil
	}
	if err := p.bdp.SyncStations(stationType, p.stations(cams), true, false); err != nil {
		return fmt.Errorf("failed syncing stations: %w", err)
	}
	for _, c := range cams {
		p.synced[c] = true
	}
	return nil
}

// HandleTransits writes one record per camera and datatype for a push, at the
// time the push was received. A record not newer than the latest of its
// timeseries is dropped by the writer, so a redelivered push changes nothing.
func (p *Pipeline) HandleTransits(ctx context.Context, raw *rdb.Raw[Payload[Transit]]) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	byCam := countByCamera(raw.Rawdata.Body)
	if len(byCam) == 0 {
		return nil
	}

	var unsynced []int
	for cam := range byCam {
		if !p.synced[cam] {
			unsynced = append(unsynced, cam)
		}
	}
	// A camera missing from the register still gets a station; the next
	// register deactivates it again.
	if len(unsynced) > 0 {
		if err := p.bdp.SyncStations(stationType, p.stations(unsynced), true, true); err != nil {
			return fmt.Errorf("failed syncing stations: %w", err)
		}
		for _, c := range unsynced {
			p.synced[c] = true
		}
	}

	dm := p.bdp.CreateDataMap()
	ts := raw.Timestamp.UnixMilli()
	for cam, c := range byCam {
		code := stationCode(cam)
		add := func(dataType string, v any) {
			dm.AddRecord(code, dataType, bdplib.CreateRecord(ts, v, p.transitPeriod))
		}
		add(dataTypeTransits, c.Total)
		add(dataTypeIn, c.In)
		add(dataTypeOut, c.Out)
		add(dataTypeItalian, c.Italian)
		add(dataTypeForeign, c.Foreign)
		add(dataTypeUnknown, c.Unknown)
		for _, vc := range vehicleClasses {
			add(classDataType(vc), c.Class[vc.ID])
		}
		add(dataTypeEuro, euroPct(c.Euro))
	}
	if err := p.bdp.PushData(stationType, dm); err != nil {
		return fmt.Errorf("failed pushing transits: %w", err)
	}
	logger.Get(ctx).Debug("transit push written", "transits", len(raw.Rawdata.Body), "cameras", len(byCam))
	return nil
}

// LoadCameras seeds the camera register from the newest stored push, so the
// first stations carry names and positions without waiting for the provider's
// next register push.
func (p *Pipeline) LoadCameras(ctx context.Context, bridge *rdb.RDBridge, db, collection string) error {
	doc, err := bridge.GetLastDocument(ctx, db, collection)
	if errors.Is(err, rdb.ErrCollectionNotFound) || errors.Is(err, rdb.ErrDocumentNotFound) {
		logger.Get(ctx).Warn("no camera register stored yet, stations start unnamed until one arrives")
		return nil
	}
	if err != nil {
		return fmt.Errorf("loading camera register %s.%s: %w", db, collection, err)
	}
	var r rdb.Raw[string]
	if err := json.Unmarshal(doc, &r); err != nil {
		return fmt.Errorf("camera register document is unreadable: %w", err)
	}
	payload, err := decodeRaw[Camera](r.Rawdata)
	if err != nil {
		return fmt.Errorf("camera register: %w", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.applyCameras(ctx, payload.Body)
}
