// SPDX-FileCopyrightText: 2024 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/noi-techpark/opendatahub-go-sdk/clib"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/ms"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/rdb"
	"github.com/noi-techpark/opendatahub-go-sdk/ingest/tr"
	"github.com/noi-techpark/opendatahub-go-sdk/tel"
	"github.com/noi-techpark/opendatahub-go-sdk/tel/logger"
	"opendatahub.com/tr-traffic-event-a22-opendata/dto"
	odhContentModel "opendatahub.com/tr-traffic-event-a22-opendata/odh-content-model"
)

const (
	SOURCE      = "a22"
	ID_TEMPLATE = "urn:announcements:a22"
	RAWFILTER   = "isnotnull(Mapping.ProviderA22Open.Id)"
)

var env struct {
	tr.Env

	ODH_CORE_URL                 string
	ODH_CORE_TOKEN_CLIENT_ID     string
	ODH_CORE_TOKEN_CLIENT_SECRET string
	ODH_CORE_TOKEN_URL           string
}

var tags clib.TagDefs
var contentClient clib.ContentAPI
var annCache *clib.Cache[odhContentModel.Announcement]
var rd *roadData
var timeNow = time.Now

func main() {
	ms.InitWithEnv(context.Background(), "", &env)
	slog.Info("Starting A22 opendata traffic event transformer...")

	defer tel.FlushOnPanic()

	slog.Info("core url", "value", env.ODH_CORE_URL)

	var err error

	rd, err = LoadRoad("../resources/a22_road.json")
	ms.FailOnError(context.Background(), err, "failed to load road data")

	contentClient, err = clib.NewContentClient(clib.Config{
		BaseURL:      env.ODH_CORE_URL,
		TokenURL:     env.ODH_CORE_TOKEN_URL,
		ClientID:     env.ODH_CORE_TOKEN_CLIENT_ID,
		ClientSecret: env.ODH_CORE_TOKEN_CLIENT_SECRET,
		DisableOAuth: env.ODH_CORE_TOKEN_URL == "",
	})
	ms.FailOnError(context.Background(), err, "failed to create client")

	annCache, err = clib.LoadExisting(context.Background(), contentClient, clib.LoadConfig[odhContentModel.Announcement]{
		EntityType:  "Announcement",
		QueryParams: map[string]string{"source": SOURCE, "rawfilter": loadFilter(time.Now())},
		IDFunc:      announcementID,
	})
	ms.FailOnError(context.Background(), err, "failed to load announcements")

	for id, entry := range annCache.Entries() {
		if !isOpen(entry.Entity) {
			annCache.Delete(id)
		}
	}

	tags, err = clib.ReadTagDefs("../resources/tags.json")
	ms.FailOnError(context.Background(), err, "failed to read tags")

	err = clib.SyncTags(context.Background(), contentClient, tags, clib.SyncTagsConfig{
		Source: "announcement",
	})
	ms.FailOnError(context.Background(), err, "failed to sync tags")

	listener := tr.NewTr[string](context.Background(), env.Env)

	err = listener.Start(context.Background(), tr.RawString2JsonMiddleware(Transform))
	ms.FailOnError(context.Background(), err, "error while listening to queue")
}

type mapperFunc func(*roadData, dto.A22OpendataEvent) (odhContentModel.Announcement, error)

func Transform(ctx context.Context, r *rdb.Raw[dto.Root]) error {
	logger.Get(ctx).Info("Processing A22 opendata events",
		"roadworks", len(r.Rawdata.RoadWorks), "traffic", len(r.Rawdata.Traffic))

	if len(r.Rawdata.RoadWorks)+len(r.Rawdata.Traffic) == 0 {
		// An empty feed is far more likely a collector or provider problem than
		// "no events at all"; the closing pass below would end every announcement.
		logger.Get(ctx).Warn("Received a batch without events, skipping processing and closing")
		return nil
	}

	sourceTime := r.Timestamp.Truncate(time.Millisecond)

	var ids []string
	for _, events := range [][]dto.A22OpendataEvent{r.Rawdata.RoadWorks, r.Rawdata.Traffic} {
		for _, event := range events {
			ids = append(ids, generateOpendataID(event))
		}
	}
	// The cache holds only active announcements; an id it lacks may still be a
	// known, ended one whose start time must be kept.
	if err := annCache.ResolveMissing(ctx, contentClient, clib.ResolveConfig[odhContentModel.Announcement]{
		EntityType:  "Announcement",
		QueryParams: map[string]string{"source": SOURCE, "rawfilter": RAWFILTER},
		IDFunc:      announcementID,
	}, ids); err != nil {
		return err
	}

	seen := map[string]struct{}{}
	var writes []clib.Write[odhContentModel.Announcement]

	processEvents := func(events []dto.A22OpendataEvent, mapper mapperFunc) {
		for _, event := range events {
			id := generateOpendataID(event)
			if _, dup := seen[id]; dup {
				logger.Get(ctx).Warn("Duplicate event in batch, skipping", "id", event.IDNotizia)
				continue
			}
			// Marked before mapping: an event that fails to map is not an ended one.
			seen[id] = struct{}{}
			existing, exists := annCache.Get(id)

			ann, err := mapper(rd, event)
			if err != nil {
				logger.Get(ctx).Warn("Failed to map event, skipping", "id", event.IDNotizia, "error", err)
				continue
			}
			ann.Mapping.ProviderA22Open.SyncTime = sourceTime

			if exists {
				ann.StartTime = existing.Entity.StartTime
			}

			hash, changed, err := annCache.HasChanged(id, ann)
			if err != nil {
				logger.Get(ctx).Error("Failed to hash announcement", "error", err)
				continue
			}
			if changed {
				writes = append(writes, clib.Write[odhContentModel.Announcement]{ID: id, Entity: ann, Hash: hash})
			}
		}
	}

	processEvents(r.Rawdata.RoadWorks, MapLavoriToAnnouncement)
	processEvents(r.Rawdata.Traffic, MapTrafficoToAnnouncement)

	// Detect ended events: open cached announcements not in the current batch
	for id, entry := range annCache.Entries() {
		if _, ok := seen[id]; ok {
			continue
		}
		if !isOpen(entry.Entity) {
			annCache.Delete(id)
			continue
		}
		ann := entry.Entity
		if ann.EndTime == nil {
			ann.EndTime = &sourceTime
		}
		ann.Mapping.ProviderA22Open.SyncTime = sourceTime
		writes = append(writes, clib.Write[odhContentModel.Announcement]{ID: id, Entity: ann, Remove: true})
	}

	logger.Get(ctx).Info("Updating changed announcements", "count", len(writes))

	if err := clib.PutMultipleCommit(ctx, contentClient, "Announcement", annCache, writes, clib.DefaultWriteChunk); err != nil {
		return fmt.Errorf("failed to update announcements: %w", err)
	}
	return nil
}

func announcementID(a odhContentModel.Announcement) string { return *a.ID }

// isOpen reports whether the announcement has not ended as of its last sync.
func isOpen(a odhContentModel.Announcement) bool {
	if a.EndTime == nil {
		return true
	}
	syncTime := a.Mapping.ProviderA22Open.SyncTime.Truncate(time.Millisecond)
	return a.EndTime.Truncate(time.Millisecond).After(syncTime)
}

// loadFilter narrows the startup load to announcements that can still be open.
// The Announcement endpoint has no active filter, so without a window the load
// walks every announcement the source ever wrote; isOpen still decides exactly.
func loadFilter(now time.Time) string {
	return fmt.Sprintf(`and(%s,or(isnull(EndTime),gt(EndTime,"%s")))`,
		RAWFILTER, now.AddDate(0, 0, -30).UTC().Format("2006-01-02T15:04:05"))
}
