// SPDX-FileCopyrightText: 2026 NOI Techpark <digital@noi.bz.it>
//
// SPDX-License-Identifier: MPL-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/noi-techpark/opendatahub-go-sdk/clib"
)

const eatingDrinkingTag = "eating drinking"

// tagValidForEntity makes the discoverswiss tags show up next to the LTS and
// ODH gastronomy tags in /Tag?validforentity=... .
var tagValidForEntity = []string{"smgpoi", "gastronomy", eatingDrinkingTag}

// tagDef is one discoverswiss tag. OdhTags are the shared Open Data Hub
// categories (Tag?validforentity=eating drinking) a restaurant of this type
// also gets, child before parent, like the LTS import does for its RID
// categories (GetODHTagListGastroCategory in opendatahub-content-api).
type tagDef struct {
	clib.TagDef
	OdhTags []string `json:"odh-tags"`
}

type tagDefs []tagDef

func readTagDefs(path string) (tagDefs, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var defs tagDefs
	if err := json.Unmarshal(data, &defs); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	for _, def := range defs {
		if !strings.HasPrefix(def.ID, source+":") || def.ID != strings.ToLower(def.ID) {
			return nil, fmt.Errorf("tag %q must be %s:<lowercase>", def.ID, source)
		}
	}
	return defs, nil
}

func (defs tagDefs) find(id string) *tagDef {
	for i := range defs {
		if defs[i].ID == id {
			return &defs[i]
		}
	}
	return nil
}

// syncTags creates or updates every discoverswiss tag. clib.SyncTags only
// creates and never sets ValidForEntity, so existing tags would keep stale data.
func syncTags(ctx context.Context, defs tagDefs) error {
	for _, def := range defs {
		tag := clib.Tag{
			ID:     clib.StringPtr(def.ID),
			Source: source,
			Active: true,
			TagName: map[string]string{
				"de": def.NameDe,
				"it": def.NameIt,
				"en": def.NameEn,
			},
			Types:          def.Types,
			ValidForEntity: tagValidForEntity,
			LicenseInfo: &clib.LicenseInfo{
				ClosedData: false,
				License:    clib.StringPtr("CC0"),
			},
		}
		if err := uploadWithOwnID(ctx, "Tag", def.ID, tag); err != nil {
			return fmt.Errorf("sync tag %s: %w", def.ID, err)
		}
	}
	return nil
}
