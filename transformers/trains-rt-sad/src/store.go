// SPDX-FileCopyrightText: 2026 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bufio"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/noi-techpark/go-netex"
)

// Store holds only the parts of a NeTEx file that are needed to enrich train positions.
// It is built by streaming through the file, so the whole document is never held in memory.
type Store struct {
	validFrom, validTo time.Time
	journeys           map[string][]Journey // by train number
	patterns           map[string]Pattern
	lines              map[string]struct{}
	displays           map[string]string // destination display id -> name
	days               map[string]struct{}
}

type Journey struct {
	ID            string
	LineRef       string
	PatternRef    string
	OperatorRef   string
	DepartureTime string
	DayTypes      []string
}

type Pattern struct {
	DirectionType string
	// last destination display ref of the pattern that is set
	DestinationDisplayRef string
}

const trainNumberPrefix = "TrainNumber:"

// Covers reports whether t lies within the validity period of the NeTEx
func (s *Store) Covers(t time.Time) bool {
	return s != nil && !s.validFrom.IsZero() && !t.Before(s.validFrom) && !t.After(s.validTo)
}

func (s *Store) FindJourney(train, day string) *Journey {
	for i, j := range s.journeys[train] {
		for _, dt := range j.DayTypes {
			if _, ok := s.days[dt+"|"+day]; ok {
				return &s.journeys[train][i]
			}
		}
	}
	return nil
}

func (s *Store) Pattern(id string) (Pattern, bool) {
	p, ok := s.patterns[id]
	return p, ok
}

func (s *Store) HasLine(id string) bool {
	_, ok := s.lines[id]
	return ok
}

func (s *Store) DestinationDisplayName(id string) (string, bool) {
	n, ok := s.displays[id]
	return n, ok
}

// ParseNetex streams through the NeTEx document and keeps only train journeys and what they reference.
// Day assignments older than two days before now are dropped.
func ParseNetex(r io.Reader, now time.Time) (*Store, error) {
	loc, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		return nil, fmt.Errorf("cannot find Europe/Rome tz data: %w", err)
	}
	s := &Store{
		journeys: map[string][]Journey{},
		patterns: map[string]Pattern{},
		lines:    map[string]struct{}{},
		displays: map[string]string{},
		days:     map[string]struct{}{},
	}
	minDay := now.AddDate(0, 0, -2).In(loc).Format("2006-01-02")

	dec := xml.NewDecoder(bufio.NewReaderSize(r, 1<<20))
	var path []string
	parent := func() string {
		if len(path) == 0 {
			return ""
		}
		return path[len(path)-1]
	}

	const layout = "2006-01-02T15:04:05"
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("could not parse netex: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name, p := t.Name.Local, parent()
			var decode any
			var done func()
			switch {
			case name == "ValidBetween" && p == "CompositeFrame":
				var vb netex.ValidBetween
				decode, done = &vb, func() {
					from, err1 := time.ParseInLocation(layout, vb.FromDate, loc)
					to, err2 := time.ParseInLocation(layout, vb.ToDate, loc)
					if err1 != nil || err2 != nil {
						// an unreadable validity must never count as valid
						s.validFrom, s.validTo = time.Time{}, time.Time{}
						return
					}
					// multiple frames: use the intersection
					if s.validFrom.IsZero() || from.After(s.validFrom) {
						s.validFrom = from
					}
					if s.validTo.IsZero() || to.Before(s.validTo) {
						s.validTo = to
					}
				}
			case name == "ServiceJourney" && p == "vehicleJourneys":
				var j netex.ServiceJourney
				decode, done = &j, func() { s.addJourney(j) }
			case name == "ServiceJourneyPattern" && p == "journeyPatterns":
				var jp netex.ServiceJourneyPattern
				decode, done = &jp, func() { s.addPattern(jp) }
			case name == "Line" && p == "lines":
				var l netex.Line
				decode, done = &l, func() { s.lines[l.Id] = struct{}{} }
			case name == "DestinationDisplay" && p == "destinationDisplays":
				var d netex.DestinationDisplay
				decode, done = &d, func() {
					if _, ok := s.displays[d.Id]; !ok {
						s.displays[d.Id] = d.Name
					}
				}
			case name == "DayTypeAssignment" && p == "dayTypeAssignments":
				var a netex.DayTypeAssignment
				decode, done = &a, func() {
					if a.Date >= minDay {
						s.days[a.DayTypeRef.Ref+"|"+a.Date] = struct{}{}
					}
				}
			}
			if decode == nil {
				path = append(path, name)
				continue
			}
			if err := dec.DecodeElement(decode, &t); err != nil {
				return nil, fmt.Errorf("could not decode netex element %s: %w", name, err)
			}
			done()
		case xml.EndElement:
			if len(path) > 0 {
				path = path[:len(path)-1]
			}
		}
	}

	if len(s.journeys) == 0 {
		return nil, errors.New("netex contains no train journeys")
	}
	s.pruneDays()
	return s, nil
}

func (s *Store) addJourney(j netex.ServiceJourney) {
	if j.TrainNumbers == nil {
		return
	}
	out := Journey{
		ID:            j.Id,
		LineRef:       j.LineRef.Ref,
		PatternRef:    j.ServiceJourneyPatternRef.Ref,
		OperatorRef:   j.OperatorRef.Ref,
		DepartureTime: j.DepartureTime,
	}
	if j.DayTypes != nil {
		for _, dt := range *j.DayTypes {
			out.DayTypes = append(out.DayTypes, dt.Ref)
		}
	}
	for _, ref := range *j.TrainNumbers {
		if i := strings.LastIndex(ref.Ref, trainNumberPrefix); i >= 0 {
			train := ref.Ref[i+len(trainNumberPrefix):]
			s.journeys[train] = append(s.journeys[train], out)
		}
	}
}

func (s *Store) addPattern(jp netex.ServiceJourneyPattern) {
	p := Pattern{DirectionType: jp.DirectionType}
	// original spec was to take the description of the last stop, but at time of writing, only the first stop has a destinationDisplay.
	// we iterate backwards through the stops and take the first one that has it set
	if jp.PointsInSequence != nil {
		pis := *jp.PointsInSequence
		for i := len(pis) - 1; i >= 0; i-- {
			if ref := pis[i].DestinationDisplayRef.Ref; ref != "" {
				p.DestinationDisplayRef = ref
				break
			}
		}
	}
	// no versioning support: like for the other lookups, the first definition wins
	if _, ok := s.patterns[jp.Id]; !ok {
		s.patterns[jp.Id] = p
	}
}

// pruneDays drops day assignments of day types that no train journey uses
func (s *Store) pruneDays() {
	used := map[string]struct{}{}
	for _, js := range s.journeys {
		for _, j := range js {
			for _, dt := range j.DayTypes {
				used[dt] = struct{}{}
			}
		}
	}
	for k := range s.days {
		dt, _, _ := strings.Cut(k, "|")
		if _, ok := used[dt]; !ok {
			delete(s.days, k)
		}
	}
}
