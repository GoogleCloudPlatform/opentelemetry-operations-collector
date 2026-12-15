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

package journaldsource

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/entry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/helper"
	"go.opentelemetry.io/collector/component"
)

const (
	decodeBytesOperatorType = "google_journald_decode_bytes"
	decodeBytesOperatorID   = "decode_journald_bytes"
	invalidUTF8Replacement  = string(utf8.RuneError)
)

// decodeBytesConfig configures a Stanza transformer operator that decodes
// journalctl --output=json byte arrays (fields containing non-UTF-8 bytes or
// non-printable control characters) into valid UTF-8 strings, replacing
// ill-formed UTF-8 sequences with U+FFFD while preserving repeated-field arrays.
//
// This runs instead of journaldreceiver's upstream convert_message_bytes option,
// which (as of v0.167.0) only inspects MESSAGE, preserves raw invalid UTF-8 on
// the wire, and collapses repeated MESSAGE string arrays to "".
type decodeBytesConfig struct {
	helper.TransformerConfig `mapstructure:",squash"`
}

func newDecodeBytesConfig() *decodeBytesConfig {
	return &decodeBytesConfig{
		TransformerConfig: helper.NewTransformerConfig(decodeBytesOperatorID, decodeBytesOperatorType),
	}
}

func (c *decodeBytesConfig) Build(set component.TelemetrySettings) (operator.Operator, error) {
	transformer, err := c.TransformerConfig.Build(set)
	if err != nil {
		return nil, fmt.Errorf("failed to build transformer config: %w", err)
	}
	return &decodeBytesTransformer{TransformerOperator: transformer}, nil
}

type decodeBytesTransformer struct {
	helper.TransformerOperator
}

func (t *decodeBytesTransformer) ProcessBatch(ctx context.Context, entries []*entry.Entry) error {
	return t.ProcessBatchWithTransform(ctx, entries, t.processWith)
}

func (t *decodeBytesTransformer) Process(ctx context.Context, e *entry.Entry) error {
	return t.ProcessWith(ctx, e, t.processWith)
}

func (*decodeBytesTransformer) processWith(e *entry.Entry) error {
	if e == nil {
		return nil
	}
	body, ok := e.Body.(map[string]any)
	if !ok {
		return nil
	}
	for k, v := range body {
		switch val := v.(type) {
		case string:
			if !utf8.ValidString(val) {
				body[k] = strings.ToValidUTF8(val, invalidUTF8Replacement)
			}
		case []any:
			if decoded, changed := decodeJournaldSlice(val); changed {
				body[k] = decoded
			}
		}
	}
	return nil
}

// decodeJournaldSlice decodes a JSON array produced by journalctl --output=json.
// A non-empty array whose elements are all integral float64 values in [0, 255]
// represents a single binary/control-character field value and is decoded to a
// valid UTF-8 string. Otherwise the slice is treated as a repeated-field array
// whose elements are strings, nil (oversized fields), or byte arrays; byte-array
// elements are decoded in place on a cloned slice and invalid UTF-8 strings are
// sanitized. Slices that do not match either shape (or need no changes) are left
// untouched and return (nil, false).
func decodeJournaldSlice(s []any) (any, bool) {
	if len(s) == 0 {
		return nil, false
	}
	if decoded, ok := decodeByteArray(s); ok {
		return decoded, true
	}

	var out []any
	for i, elem := range s {
		switch ev := elem.(type) {
		case string:
			if !utf8.ValidString(ev) {
				if out == nil {
					out = slices.Clone(s)
				}
				out[i] = strings.ToValidUTF8(ev, invalidUTF8Replacement)
			}
		case nil:
		case []any:
			decoded, ok := decodeByteArray(ev)
			if !ok {
				return nil, false
			}
			if out == nil {
				out = slices.Clone(s)
			}
			out[i] = decoded
		default:
			return nil, false
		}
	}
	if out == nil {
		return nil, false
	}
	return out, true
}

func decodeByteArray(s []any) (string, bool) {
	if len(s) == 0 {
		return "", false
	}
	if _, ok := asByte(s[0]); !ok {
		return "", false
	}
	buf := make([]byte, len(s))
	for i, elem := range s {
		b, ok := asByte(elem)
		if !ok {
			return "", false
		}
		buf[i] = b
	}
	return strings.ToValidUTF8(string(buf), invalidUTF8Replacement), true
}

func asByte(v any) (byte, bool) {
	f, ok := v.(float64)
	if !ok || f < 0 || f > 255 || math.Trunc(f) != f || math.Signbit(f) {
		return 0, false
	}
	return byte(f), true
}
