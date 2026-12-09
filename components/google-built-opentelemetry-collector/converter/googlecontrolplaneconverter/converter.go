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

package googlecontrolplaneconverter

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"go.opentelemetry.io/collector/confmap"
	"go.uber.org/zap"
)

const configKey = "googlecontrolplane"

// validTopLevelKeys are the top-level Collector configuration sections accepted
// by otelcol's config unmarshaler.
var validTopLevelKeys = map[string]struct{}{
	"receivers":  {},
	"processors": {},
	"exporters":  {},
	"connectors": {},
	"extensions": {},
	"service":    {},
}

var (
	// ErrInvalidConfigType is returned when the top-level googlecontrolplane key
	// does not expand to a Collector configuration map (for example, an
	// unexpanded URI string missing ${...}).
	ErrInvalidConfigType = errors.New("googlecontrolplane must expand to a Collector configuration map (for example, ${googlecontrolplane:...})")

	// ErrUnexpectedTopLevelKey is returned when the map under googlecontrolplane
	// contains keys outside standard Collector top-level sections.
	ErrUnexpectedTopLevelKey = errors.New("unexpected key under googlecontrolplane")
)

var _ confmap.Converter = (*converter)(nil)

type converter struct {
	logger *zap.Logger
}

// NewFactory returns a confmap.ConverterFactory that hoists a top-level
// `googlecontrolplane:` configuration map into the root Collector configuration
// and overlays the remaining local configuration on top of it.
func NewFactory() confmap.ConverterFactory {
	return confmap.NewConverterFactory(newConverter)
}

func newConverter(set confmap.ConverterSettings) confmap.Converter {
	return &converter{
		logger: set.Logger,
	}
}

func (c *converter) Convert(_ context.Context, conf *confmap.Conf) error {
	if !conf.IsSet(configKey) {
		return nil
	}

	raw := conf.Get(configKey)
	if raw == nil {
		conf.Delete(configKey)
		return nil
	}

	cpMap, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: got %T", ErrInvalidConfigType, raw)
	}

	if len(cpMap) == 0 {
		conf.Delete(configKey)
		return nil
	}

	var invalidKeys []string
	for k := range cpMap {
		if _, valid := validTopLevelKeys[k]; !valid {
			invalidKeys = append(invalidKeys, k)
		}
	}
	if len(invalidKeys) > 0 {
		slices.Sort(invalidKeys)
		return fmt.Errorf("%w %v: %w", ErrUnexpectedTopLevelKey, invalidKeys, ErrInvalidConfigType)
	}

	cpConf := confmap.NewFromStringMap(cpMap)
	conf.Delete(configKey)

	// Snapshot the remaining local configuration so it can be layered on top of
	// the control plane configuration, matching `--config=googlecontrolplane:... --config=config.yaml`.
	localMap := conf.ToStringMap()
	for k := range localMap {
		conf.Delete(k)
	}

	if err := conf.Merge(cpConf); err != nil {
		return fmt.Errorf("failed to merge %s configuration: %w", configKey, err)
	}
	if len(localMap) > 0 {
		if err := conf.Merge(confmap.NewFromStringMap(localMap)); err != nil {
			return fmt.Errorf("failed to overlay local configuration onto %s configuration: %w", configKey, err)
		}
	}

	if c.logger != nil {
		c.logger.Debug("merged top-level googlecontrolplane configuration into root config")
	}

	return nil
}
