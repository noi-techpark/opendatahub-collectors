// SPDX-FileCopyrightText: 2026 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
)

// Every targasystem topic shares this envelope. The header times are useless as
// event times (ts_invio is the send time, hash_date the provider's last config
// change), so only the body is read.
type Payload[T any] struct {
	Header struct {
		Topic string `json:"topic"`
	} `json:"header"`
	Body []T `json:"body"`
}

// Camera is one row of the "anagrafica" topic, the provider's camera register.
type Camera struct {
	CamID  int     `json:"cam_id"`
	Desc   string  `json:"desc"`
	Lat    float64 `json:"gps_lat"`
	Lon    float64 `json:"gps_lon"`
	Status int     `json:"status"`
}

// Transit is one vehicle passing a camera. There is no transit id, so two
// identical rows are indistinguishable from a resend and both are counted.
type Transit struct {
	CamID       int    `json:"cam_id"`
	TransitDate string `json:"transit_date"`
	Adr         string `json:"adr"`
	ClassID     int    `json:"class_id"`
	Nazione     string `json:"nazione"`
	Provincia   string `json:"provincia"`
	Euro        int    `json:"euro"`
	Dir         string `json:"dir"`
}

// decodeRaw reads a rest-push rawdata value, which is the request body base64
// encoded.
func decodeRaw[T any](rawdata string) (Payload[T], error) {
	var p Payload[T]
	b, err := base64.StdEncoding.DecodeString(rawdata)
	if err != nil {
		return p, fmt.Errorf("rawdata is not base64: %w", err)
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, fmt.Errorf("rawdata is not a targasystem payload: %w", err)
	}
	return p, nil
}
