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
	"opendatahub.com/tr-traffic-event-prov-bz/dto"
	odhContentModel "opendatahub.com/tr-traffic-event-prov-bz/odh-content-model"
)

const (
	SOURCE            = "PROVINCE_BZ"
	ID_TEMPLATE       = "urn:announcements:provincebz"
	PROVIDER_TIMEZONE = "Europe/Rome"
	RAWFILTER         = "isnotnull(Mapping.ProviderProvinceBz.Id)"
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
var location *time.Location

func main() {
	ms.InitWithEnv(context.Background(), "", &env)
	slog.Info("Starting traffic-event-prov-bz transformer...")

	defer tel.FlushOnPanic()

	slog.Info("core url", "value", env.ODH_CORE_URL)

	var err error
	location, err = time.LoadLocation(PROVIDER_TIMEZONE)
	ms.FailOnError(context.Background(), err, "failed to load timezone")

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

func Transform(ctx context.Context, r *rdb.Raw[[]dto.TrafficEvent]) error {
	logger.Get(ctx).Info("Processing announcements", "count", len(r.Rawdata))

	if len(r.Rawdata) == 0 {
		// An empty feed is far more likely a collector or provider problem than
		// "no events at all"; the closing pass below would end every announcement.
		logger.Get(ctx).Warn("Received a batch without events, skipping processing and closing")
		return nil
	}

	// Content can't handle nanoseconds; truncate so SyncTime and EndTime
	// share the same precision when compared.
	sourceTime := r.Timestamp.Truncate(time.Millisecond)

	ids := make([]string, len(r.Rawdata))
	for i, a := range r.Rawdata {
		ids[i] = generateID(a)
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

	for i, a := range r.Rawdata {
		id := ids[i]
		if _, dup := seen[id]; dup {
			logger.Get(ctx).Warn("Duplicate event in batch, skipping", "messageId", a.MessageID.String(), "id", id)
			continue
		}
		// Marked before mapping: an event that fails to map is not an ended one.
		seen[id] = struct{}{}
		existing, exists := annCache.Get(id)

		ann, err := MapTrafficEventToAnnouncement(tags, a, id)
		if err != nil {
			// Skip a single malformed event instead of failing the whole
			// batch (which would otherwise stall the queue indefinitely).
			logger.Get(ctx).Warn("Failed to map event, skipping", "messageId", a.MessageID.String(), "error", err)
			continue
		}
		ann.Mapping.ProviderProvinceBz.SyncTime = sourceTime

		// Preserve the original start time once it has been established.
		if exists {
			ann.StartTime = existing.Entity.StartTime
		}

		hash, changed, err := annCache.HasChanged(id, ann)
		if err != nil {
			logger.Get(ctx).Error("Failed to hash announcement", "messageId", a.MessageID.String(), "error", err)
			continue
		}
		if changed {
			writes = append(writes, clib.Write[odhContentModel.Announcement]{ID: id, Entity: ann, Hash: hash})
		}
	}

	// Detect ended announcements: open cached entries not present in this batch.
	for id, entry := range annCache.Entries() {
		if _, ok := seen[id]; ok {
			continue
		}
		if !isOpen(entry.Entity) {
			annCache.Delete(id)
			continue
		}
		ann := entry.Entity
		// Only close announcements the provider left open-ended. A planned end
		// date from the feed is the better answer than "the batch that stopped
		// listing it", and overwriting it rewrites future end dates to now on
		// every restart.
		if ann.EndTime == nil {
			ann.EndTime = &sourceTime
		}
		ann.Mapping.ProviderProvinceBz.SyncTime = sourceTime
		writes = append(writes, clib.Write[odhContentModel.Announcement]{ID: id, Entity: ann, Remove: true})
	}

	logger.Get(ctx).Info("Proceeding updating changed announcements", "count", len(writes))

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
	syncTime := a.Mapping.ProviderProvinceBz.SyncTime.Truncate(time.Millisecond)
	return a.EndTime.Truncate(time.Millisecond).After(syncTime)
}

// loadFilter narrows the startup load to announcements that can still be open.
// The Announcement endpoint has no active filter, so without a window the load
// walks every announcement the source ever wrote; isOpen still decides exactly.
func loadFilter(now time.Time) string {
	return fmt.Sprintf(`and(%s,or(isnull(EndTime),gt(EndTime,"%s")))`,
		RAWFILTER, now.AddDate(0, 0, -30).UTC().Format("2006-01-02T15:04:05"))
}
