// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package aliasconverter // import "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/components/google-built-opentelemetry-collector/provider/googlecontrolplaneprovider/aliasconverter"

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/GoogleCloudPlatform/opentelemetry-operations-collector/pkg/googlepolicy"
	"go.opentelemetry.io/collector/confmap"
	"go.uber.org/zap"
)

const (
	sectionExtensions = "extensions"
	sectionProcessors = "processors"
	sectionReceivers  = "receivers"
	sectionExporters  = "exporters"
)

var (
	orderedSections = []string{sectionExtensions, sectionProcessors, sectionReceivers}

	// canonicalToAlias maps each canonical component type emitted by
	// googlecontrolplaneprovider back to its legacy deprecated alias.
	canonicalToAlias = map[string]map[string]string{
		sectionExtensions: {
			"google_client_auth": "googleclientauth",
		},
		sectionProcessors: {
			"resource_detection": "resourcedetection",
		},
		sectionReceivers: {
			"file_log":          "filelog",
			"host_metrics":      "hostmetrics",
			"windows_event_log": "windowseventlog",
		},
	}
)

type converter struct {
	logger   *zap.Logger
	isActive func() bool
}

// NewFactory returns a confmap.ConverterFactory that merges and rewrites legacy
// component type aliases onto matching canonical components when the
// googlecontrolplane provider is active.
func NewFactory() confmap.ConverterFactory {
	return confmap.NewConverterFactory(func(set confmap.ConverterSettings) confmap.Converter {
		return newConverter(set.Logger, googlepolicy.IsControlPlaneActive)
	})
}

func newConverter(logger *zap.Logger, isActive func() bool) *converter {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &converter{
		logger:   logger,
		isActive: isActive,
	}
}

func (c *converter) Convert(_ context.Context, conf *confmap.Conf) error {
	if conf == nil || !c.isActive() {
		return nil
	}

	remaps, err := collectRemaps(conf)
	if err != nil {
		return err
	}
	if len(remaps) == 0 {
		return nil
	}

	for _, section := range orderedSections {
		sectionRemaps := remaps[section]
		for _, aliasID := range slices.Sorted(maps.Keys(sectionRemaps)) {
			canonicalID := sectionRemaps[aliasID]
			aliasKey := section + confmap.KeyDelimiter + aliasID
			if !conf.IsSet(aliasKey) {
				continue
			}
			aliasSub, err := conf.Sub(aliasKey)
			if err != nil {
				return err
			}
			if aliasData := aliasSub.ToStringMap(); len(aliasData) > 0 {
				override := confmap.NewFromStringMap(map[string]any{
					section: map[string]any{canonicalID: aliasData},
				})
				if err := conf.Merge(override); err != nil {
					return err
				}
			}
			conf.Delete(aliasKey)
			c.warn(aliasID, canonicalID, aliasKey)
		}
	}

	if extRemaps := remaps[sectionExtensions]; len(extRemaps) > 0 {
		if err := c.rewriteIDList(conf, "service"+confmap.KeyDelimiter+"extensions", extRemaps, true); err != nil {
			return err
		}
		if err := c.rewriteAuthenticators(conf, extRemaps); err != nil {
			return err
		}
	}

	recRemaps := remaps[sectionReceivers]
	procRemaps := remaps[sectionProcessors]
	if len(recRemaps) > 0 || len(procRemaps) > 0 {
		if err := c.rewritePipelines(conf, recRemaps, procRemaps); err != nil {
			return err
		}
	}

	return nil
}

// collectRemaps returns section -> (aliasID -> canonicalID) for every named
// canonical component currently present in conf. Unnamed entries are skipped
// because googlecontrolplaneprovider never generates unnamed instances of these
// five types.
func collectRemaps(conf *confmap.Conf) (map[string]map[string]string, error) {
	var remaps map[string]map[string]string
	for _, section := range orderedSections {
		if !conf.IsSet(section) {
			continue
		}
		sub, err := conf.Sub(section)
		if err != nil {
			return nil, err
		}
		aliases := canonicalToAlias[section]
		for id := range sub.ToStringMap() {
			compType, name, hasName := strings.Cut(id, "/")
			if !hasName || name == "" {
				continue
			}
			aliasType, ok := aliases[compType]
			if !ok {
				continue
			}
			if remaps == nil {
				remaps = make(map[string]map[string]string)
			}
			if remaps[section] == nil {
				remaps[section] = make(map[string]string)
			}
			remaps[section][aliasType+"/"+name] = id
		}
	}
	return remaps, nil
}

func (c *converter) rewritePipelines(conf *confmap.Conf, recRemaps, procRemaps map[string]string) error {
	pipelinesKey := "service" + confmap.KeyDelimiter + "pipelines"
	if !conf.IsSet(pipelinesKey) {
		return nil
	}
	pipesSub, err := conf.Sub(pipelinesKey)
	if err != nil {
		return err
	}
	for _, pipeID := range slices.Sorted(maps.Keys(pipesSub.ToStringMap())) {
		prefix := pipelinesKey + confmap.KeyDelimiter + pipeID + confmap.KeyDelimiter
		if len(recRemaps) > 0 {
			if err := c.rewriteIDList(conf, prefix+sectionReceivers, recRemaps, true); err != nil {
				return err
			}
		}
		if len(procRemaps) > 0 {
			if err := c.rewriteIDList(conf, prefix+sectionProcessors, procRemaps, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *converter) rewriteIDList(conf *confmap.Conf, key string, sectionRemaps map[string]string, dedupe bool) error {
	if !conf.IsSet(key) {
		return nil
	}
	var items []any
	switch v := conf.Get(key).(type) {
	case []any:
		items = v
	case []string:
		items = make([]any, len(v))
		for i, s := range v {
			items[i] = s
		}
	default:
		return nil
	}

	updated := make([]any, 0, len(items))
	var seen map[string]bool
	if dedupe {
		seen = make(map[string]bool, len(items))
	}
	changed := false
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			updated = append(updated, item)
			continue
		}
		if canonicalID, mapped := sectionRemaps[s]; mapped {
			c.warn(s, canonicalID, key)
			s = canonicalID
			changed = true
		}
		if dedupe {
			if seen[s] {
				continue
			}
			seen[s] = true
		}
		updated = append(updated, s)
	}
	if !changed {
		return nil
	}
	// Delete first so confmap.enableMergeAppendOption replaces the slice rather
	// than appending back onto the original list containing the alias.
	conf.Delete(key)
	return conf.Merge(confmap.NewFromStringMap(map[string]any{key: updated}))
}

func (c *converter) rewriteAuthenticators(conf *confmap.Conf, extRemaps map[string]string) error {
	keys := slices.Clone(conf.AllKeys())
	slices.Sort(keys)
	for _, key := range keys {
		section, rest, ok := strings.Cut(key, confmap.KeyDelimiter)
		if !ok || (section != sectionExporters && section != sectionReceivers && section != sectionExtensions) {
			continue
		}
		compID, relPath, ok := strings.Cut(rest, confmap.KeyDelimiter)
		if !ok {
			continue
		}
		compType, _, _ := strings.Cut(compID, "/")

		if section == sectionReceivers && (compType == "http_check" || compType == "httpcheck") && relPath == "targets" {
			if err := c.rewriteTargetAuthenticators(conf, key, extRemaps); err != nil {
				return err
			}
			continue
		}
		if !isAuthenticatorPath(section, compType, relPath) {
			continue
		}
		val, ok := conf.Get(key).(string)
		if !ok {
			continue
		}
		canonicalID, mapped := extRemaps[val]
		if !mapped {
			continue
		}
		if err := conf.Merge(confmap.NewFromStringMap(map[string]any{key: canonicalID})); err != nil {
			return err
		}
		c.warn(val, canonicalID, key)
	}
	return nil
}

func isAuthenticatorPath(section, compType, relPath string) bool {
	d := confmap.KeyDelimiter
	if relPath == "auth"+d+"authenticator" || strings.HasSuffix(relPath, d+"auth"+d+"authenticator") {
		return true
	}
	switch section + ":" + compType {
	case sectionExporters + ":googlecloud":
		return relPath == "authenticator"
	case sectionExtensions + ":headers_setter":
		return relPath == "additional_auth"
	case sectionExtensions + ":opamp":
		return relPath == "server"+d+"ws"+d+"auth" || relPath == "server"+d+"http"+d+"auth"
	default:
		return false
	}
}

func (c *converter) rewriteTargetAuthenticators(conf *confmap.Conf, key string, extRemaps map[string]string) error {
	rawTargets, ok := conf.Get(key).([]any)
	if !ok {
		return nil
	}
	var updated []any
	for i, rawTarget := range rawTargets {
		target, ok := rawTarget.(map[string]any)
		if !ok {
			continue
		}
		auth, ok := target["auth"].(map[string]any)
		if !ok {
			continue
		}
		val, ok := auth["authenticator"].(string)
		if !ok {
			continue
		}
		canonicalID, mapped := extRemaps[val]
		if !mapped {
			continue
		}
		if updated == nil {
			updated = slices.Clone(rawTargets)
		}
		authCopy := maps.Clone(auth)
		authCopy["authenticator"] = canonicalID
		targetCopy := maps.Clone(target)
		targetCopy["auth"] = authCopy
		updated[i] = targetCopy
		d := confmap.KeyDelimiter
		c.warn(val, canonicalID, fmt.Sprintf("%s[%d]%sauth%sauthenticator", key, i, d, d))
	}
	if updated == nil {
		return nil
	}
	return conf.Merge(confmap.NewFromStringMap(map[string]any{key: updated}))
}

func (c *converter) warn(oldID, newID, location string) {
	c.logger.Warn(
		"remapped deprecated googlecontrolplane component alias to canonical name; update your configuration before this compatibility mapping is removed in a future release",
		zap.String("old_id", oldID),
		zap.String("new_id", newID),
		zap.String("location", location),
	)
}
