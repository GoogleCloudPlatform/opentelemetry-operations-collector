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

// NewFactory returns a warn-only confmap.ConverterFactory that logs a warning
// when legacy component type aliases appear alongside matching canonical
// components while the googlecontrolplane provider is active. It never mutates
// the resolved configuration.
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

	for _, section := range orderedSections {
		if !conf.IsSet(section) {
			continue
		}
		sub, err := conf.Sub(section)
		if err != nil {
			continue
		}
		sectionMap := sub.ToStringMap()
		aliases := canonicalToAlias[section]

		var matches map[string]string
		for id := range sectionMap {
			compType, name, hasName := strings.Cut(id, "/")
			if !hasName || name == "" {
				continue
			}
			aliasType, ok := aliases[compType]
			if !ok {
				continue
			}
			aliasID := aliasType + "/" + name
			if _, exists := sectionMap[aliasID]; !exists {
				continue
			}
			if matches == nil {
				matches = make(map[string]string)
			}
			matches[aliasID] = id
		}

		for _, aliasID := range slices.Sorted(maps.Keys(matches)) {
			c.logger.Warn(
				"Deprecated component type alias does not match policy-generated component and will not be merged; use the canonical component name instead",
				zap.String("old_id", aliasID),
				zap.String("new_id", matches[aliasID]),
				zap.String("location", section+confmap.KeyDelimiter+aliasID),
			)
		}
	}

	return nil
}
