// SPDX-FileCopyrightText: 2026 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"os"
	"time"

	"github.com/noi-techpark/go-bdp-client/bdplib"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/ms"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/rdb"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/tr"
	"github.com/noi-techpark/opendatahub-go-sdk/tel"
)

var env struct {
	tr.Env

	MQ_CAMERA_QUEUE  string
	MQ_CAMERA_KEY    string
	MQ_CAMERA_CLIENT string

	RAW_DB                string `default:"targasystem"`
	RAW_CAMERA_COLLECTION string `default:"traffic-bz-camera"`

	// The provider's push intervals, recorded as the measurements' period.
	TRANSIT_PERIOD time.Duration `default:"2m"`
	CAMERA_PERIOD  time.Duration `default:"15m"`
}

func main() {
	ctx := context.Background()
	ms.InitWithEnv(ctx, "", &env)
	defer tel.FlushOnPanic()

	b := bdplib.FromEnv(bdplib.BdpEnv{
		BDP_BASE_URL:           os.Getenv("BDP_BASE_URL"),
		BDP_PROVENANCE_VERSION: os.Getenv("BDP_PROVENANCE_VERSION"),
		BDP_PROVENANCE_NAME:    os.Getenv("BDP_PROVENANCE_NAME"),
		BDP_ORIGIN:             os.Getenv("BDP_ORIGIN"),
		BDP_TOKEN_URL:          os.Getenv("ODH_TOKEN_URL"),
		BDP_CLIENT_ID:          os.Getenv("ODH_CLIENT_ID"),
		BDP_CLIENT_SECRET:      os.Getenv("ODH_CLIENT_SECRET"),
	})
	ms.FailOnError(ctx, syncDataTypes(b), "failed to sync data types")

	p := NewPipeline(b, env.TRANSIT_PERIOD, env.CAMERA_PERIOD)
	ms.FailOnError(ctx, p.LoadCameras(ctx, rdb.NewRDBridge(env.RdbEnv), env.RAW_DB, env.RAW_CAMERA_COLLECTION),
		"failed loading camera register")

	transits := tr.NewTr[string](ctx, env.Env)
	cameras := tr.NewTr[string](ctx, cameraEnv())

	// Start blocks until its AMQP channel closes, which no listener recovers
	// from on its own. Report whichever stops first and let the pod restart.
	stopped := make(chan error, 2)
	go func() {
		stopped <- transits.Start(ctx, tr.RawBase64JsonMiddleware[Payload[Transit]](p.HandleTransits))
	}()
	go func() {
		stopped <- cameras.Start(ctx, tr.RawBase64JsonMiddleware[Payload[Camera]](p.HandleCameras))
	}()
	ms.FailOnError(ctx, <-stopped, "queue listener stopped")
}

// cameraEnv reuses the broker settings of the transit queue and overrides only
// what identifies the camera register queue.
func cameraEnv() tr.Env {
	e := env.Env
	e.MQ_QUEUE = env.MQ_CAMERA_QUEUE
	e.MQ_KEY = env.MQ_CAMERA_KEY
	e.MQ_CLIENT = env.MQ_CAMERA_CLIENT
	return e
}
