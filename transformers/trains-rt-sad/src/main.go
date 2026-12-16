// SPDX-FileCopyrightText: 2026 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jlaffaye/ftp"
	"github.com/noi-techpark/go-bdp-client/bdplib"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/ms"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/rdb"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/tr"
	"github.com/noi-techpark/opendatahub-go-sdk/tel"
)

var env struct {
	tr.Env
	bdplib.BdpEnv
	FILESERVER_HOST string `default:"http://files-nginx-internal.core.svc.cluster.local"`
}

type Dto struct {
	Status string `json:"status"`
	Data   []struct {
		RollingStock struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"rolling_stock"`
		Position struct {
			Latitude  float64 `json:"latitude"`
			Longitude float64 `json:"longitude"`
			Time      string  `json:"time"`
		} `json:"position"`
		Status struct {
			Code int    `json:"code"`
			Time string `json:"time"`
		} `json:"status"`
		Trip struct {
			// These fields are sometimes "0" and sometimes 0
			Line  json.Number `json:"line"`
			Trip  json.Number `json:"trip"`
			Train string      `json:"train"`
			Delay int         `json:"delay"`
			Time  string      `json:"time"`
		} `json:"trip"`
		Composition struct {
			Chain struct {
				PositionInChain int      `json:"positionInChain"`
				Chain           []string `json:"chain"`
			} `json:"chain"`
			Time string `json:"time"`
		} `json:"composition"`
	} `json:"data"`
}

func main() {
	ctx := context.Background()
	ms.InitWithEnv(ctx, "", &env)
	slog.Info("Starting data transformer...")

	defer tel.FlushOnPanic()

	var store *Store
	nTime := time.Time{}

	var mu sync.Mutex

	listener := tr.NewTr[string](ctx, env.Env)
	err := listener.Start(ctx, func(ctx context.Context, r *rdb.Raw[string]) error {
		// Every 24 hours there is a new Netex file. Make sure we're somewhat up to date,
		// and never keep working with one that doesn't cover the current time anymore
		mu.Lock()
		defer mu.Unlock()
		if time.Since(nTime).Hours() > 24 || !store.Covers(time.Now()) {
			var err error
			store, err = loadNetex(time.Now())
			ms.FailOnError(ctx, err, "no valid NeTEx timetable available")
			nTime = time.Now()
			slog.Info("Successfully downloaded new NeTEx")
		}

		dto := Dto{}
		if err := json.Unmarshal([]byte(r.Rawdata), &dto); err != nil {
			return err
		}

		s, err := raw2Siri(r.Timestamp, dto, store)
		if err != nil {
			return err
		}

		siriBytes, err := json.MarshalIndent(s, "", "  ")
		if err != nil {
			return err
		}
		if err := putFile(env.FILESERVER_HOST, "/siri-lite/vehicle-monitoring/trains/sad.json", siriBytes); err != nil {
			return err
		}

		siriBytes, err = xml.MarshalIndent(s, "", "  ")
		if err != nil {
			return err
		}
		if err := putFile(env.FILESERVER_HOST, "/siri-lite/vehicle-monitoring/trains/sad.xml", siriBytes); err != nil {
			return err
		}

		return nil
	})

	ms.FailOnError(ctx, err, "error while listening to queue")
}

func raw2Siri(refTime time.Time, r Dto, store *Store) (Siri, error) {
	producer := "SAD"
	respTs := time.Now().Format(time.RFC3339)
	s := NewSiri()
	s.ServiceDelivery.ProducerRef = producer
	s.ServiceDelivery.ResponseTimestamp = respTs
	s.ServiceDelivery.VehicleMonitoringDelivery.ResponseTimestamp = respTs

	locItaly, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		return s, fmt.Errorf("cannot find Europe/Rome tz data: %w", err)
	}

	parseTs := func(ts string) time.Time {
		tm, err := time.ParseInLocation("2006-01-02 15:04:05", ts, locItaly)
		if err != nil {
			fmt.Println(err)
			return time.Time{}
		}
		return tm
	}

	for _, upd := range r.Data {
		// filter out trains which have state different from 3 and state = 3 but with “old” timestamps
		statusTime := parseTs(upd.Status.Time)
		train := upd.Trip.Train
		// TODO: define exactly what old timestamp means
		if upd.Status.Code != 3 || refTime.Sub(statusTime).Hours() > 24 || train == "" {
			continue
		}

		va := VehicleActivity{}
		posTime := parseTs(upd.Position.Time)
		if refTime.Before(posTime) {
			slog.Warn("implausible posTime in the future", "Position.Time", upd.Position.Time, "parsed", posTime, "refTime", refTime, "train", train)
		}
		va.RecordedAtTime = posTime.Format(time.RFC3339)
		va.ValidUntilTime = posTime.Add(time.Hour * 24).Format(time.RFC3339)
		vj := &va.MonitoredVehicleJourney

		tripTime := parseTs(upd.Trip.Time)
		nJourney := store.FindJourney(train, tripTime.Format("2006-01-02"))
		if nJourney == nil {
			slog.Warn("could not find journey for train in static data. Ignoring record", "train", train)
			continue
		}
		vj.LineRef = nJourney.LineRef

		nJourneyPattern, ok := store.Pattern(nJourney.PatternRef)
		if !ok {
			return s, fmt.Errorf("could not find journey pattern for train %s in static data", train)
		}
		vj.DirectionRef = nJourneyPattern.DirectionType

		vj.FramedVehicleJourneyRef.DataFrameRef = refTime.Format("2006-01-02")
		vj.FramedVehicleJourneyRef.DatedVehicleJourneyRef = nJourney.ID

		if !store.HasLine(nJourney.LineRef) {
			return s, fmt.Errorf("could not find Line %s in static data", nJourney.LineRef)
		}
		// All trains are always just called REG in the Line, so we use the train number we have
		vj.PublishedLineName = train

		if name, ok := store.DestinationDisplayName(nJourneyPattern.DestinationDisplayRef); ok {
			vj.DirectionName = name
		}

		vj.OperatorRef = nJourney.OperatorRef

		vj.ProductCategoryRef = "unknown"
		vj.Monitored = true
		vj.InCongestion = false
		vj.VehicleLocation.Latitude = float32(upd.Position.Latitude)
		vj.VehicleLocation.Longitude = float32(upd.Position.Longitude)
		delay := upd.Trip.Delay
		scheduledStart, err := journeyScheduledStart(nJourney, tripTime, locItaly)
		if err != nil {
			return s, fmt.Errorf("could not determine scheduled start for train %s: %w", train, err)
		}
		if delay < 0 && refTime.Before(scheduledStart) {
			slog.Warn("suppressing negative delay before scheduled journey start", "train", train, "delay", delay, "scheduledStart", scheduledStart)
			delay = 0
		}
		vj.Delay = mapDelay(delay)
		vj.VehicleRef = train //TODO: this is not correct, should be a valid ID, but there are no vehicles defined in the reference Netex. Sta does it like this on their other SIRI-VM though

		s.ServiceDelivery.VehicleMonitoringDelivery.VehicleActivity = append(s.ServiceDelivery.VehicleMonitoringDelivery.VehicleActivity, va)
	}
	return s, nil
}

func journeyScheduledStart(j *Journey, date time.Time, loc *time.Location) (time.Time, error) {
	if j.DepartureTime == "" {
		return time.Time{}, fmt.Errorf("journey %s has no DepartureTime", j.ID)
	}
	return time.ParseInLocation("2006-01-02 15:04:05", date.Format("2006-01-02")+" "+j.DepartureTime, loc)
}

func mapDelay(d int) string {
	// delay for Siri is in seconds, source is in minutes
	delay := d * 60

	if delay < 0 {
		// xml time period format requiest the minus sign to be in front if negative
		return fmt.Sprintf("-PT%dS", -delay)
	}
	return fmt.Sprintf("PT%dS", delay)
}

// loadNetex downloads the newest NeTEx from the folder of the current year and,
// if it does not cover now (the timetable year changed), from the folder of the next year.
func loadNetex(now time.Time) (*Store, error) {
	var errs []error
	for _, year := range []int{now.Year(), now.Year() + 1} {
		st, err := downloadLatestNetex(year, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("%d: %w", year, err))
			slog.Warn("could not get NeTEx", "year", year, "error", err)
			continue
		}
		if !st.Covers(now) {
			errs = append(errs, fmt.Errorf("%d: NeTEx is valid %s - %s, which does not cover %s", year, st.validFrom, st.validTo, now.Format(time.RFC3339)))
			slog.Warn("NeTEx does not cover current time, trying next year", "year", year, "from", st.validFrom, "to", st.validTo)
			continue
		}
		return st, nil
	}
	return nil, fmt.Errorf("neither the current nor the next year's NeTEx covers %s: %w", now.Format(time.RFC3339), errors.Join(errs...))
}

func downloadLatestNetex(year int, now time.Time) (*Store, error) {
	ftpHost := "ftp.sta.bz.it:21"
	// "all" instead of "allTrains": the latter is no longer updated with the new timetable
	ftpDir := fmt.Sprintf("/netex/%d/plan/all", year)

	conn, err := ftp.Dial(ftpHost, ftp.DialWithTimeout(10*time.Second))
	if err != nil {
		return nil, fmt.Errorf("failed to connect: %w", err)
	}
	defer conn.Quit()

	if err := conn.Login("anonymous", "anonymous"); err != nil {
		return nil, fmt.Errorf("failed to login: %w", err)
	}

	entries, err := conn.List(ftpDir)
	if err != nil {
		return nil, fmt.Errorf("failed to list directory: %w", err)
	}

	var xmlEntries []*ftp.Entry
	for _, e := range entries {
		if e.Type == ftp.EntryTypeFile && strings.HasSuffix(e.Name, ".xml") {
			xmlEntries = append(xmlEntries, e)
		}
	}
	if len(xmlEntries) == 0 {
		return nil, fmt.Errorf("no XML files found in %s", ftpDir)
	}

	sort.Slice(xmlEntries, func(i, j int) bool {
		return xmlEntries[i].Time.After(xmlEntries[j].Time)
	})

	latest := xmlEntries[0].Name
	slog.Info("Downloading NeTEx", "file", ftpDir+"/"+latest)

	r, err := conn.Retr(ftpDir + "/" + latest)
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve file: %w", err)
	}
	defer r.Close()

	return ParseNetex(r, now)
}

func putFile(host, path string, data []byte) error {
	url := host + path
	req, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("creating request: %w", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("executing request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected status: %s", resp.Status)
	}

	return nil
}
