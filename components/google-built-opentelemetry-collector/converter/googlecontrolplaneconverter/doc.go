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

// Package googlecontrolplaneconverter implements a confmap.Converter that
// allows configuring the googlecontrolplane provider from a top-level
// `googlecontrolplane:` key inside a Collector config file (for example,
// `googlecontrolplane: ${googlecontrolplane:xds://...}`).
package googlecontrolplaneconverter // import "github.com/GoogleCloudPlatform/opentelemetry-operations-collector/components/google-built-opentelemetry-collector/converter/googlecontrolplaneconverter"
