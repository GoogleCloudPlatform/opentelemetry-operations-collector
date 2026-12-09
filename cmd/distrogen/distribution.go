// Copyright 2025 Google LLC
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

package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/go-cmp/cmp"
	"go.yaml.in/yaml/v4"
)

var (
	ErrNoDiff = errors.New("no differences found with previous generation")
)

const (
	// -rw-r--r--
	DefaultFileMode fs.FileMode = 0644

	ToolsDir = ".tools"

	DefaultPrereleaseIdentifier = "hotfix"
)

var (
	VersionRegex          = regexp.MustCompile(`^(\d+\.\d+\.\d+)(?:-([^.]+)\.(\d+))?$`)
	goFIPS140VersionRegex = regexp.MustCompile(`^(off|latest|certified|inprocess|v\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)$`)
)

const (
	tempOCBDirname      = "_build"
	permanentOCBDirname = "generated_collector"
)

type BuildContainerOption string

const (
	Alpine BuildContainerOption = "alpine"
	Debian BuildContainerOption = "debian"
)

// DistributionSpec is the specification for a new OpenTelemetry Collector distribution.
// It contains all the information that will be formatted into the default set of
// templates/user provided templates.
type DistributionSpec struct {
	Path                        string                  `yaml:"-"`
	Name                        string                  `yaml:"name"`
	Module                      string                  `yaml:"module"`
	DisplayName                 string                  `yaml:"display_name"`
	Description                 string                  `yaml:"description"`
	Blurb                       string                  `yaml:"blurb"`
	BuildContainer              BuildContainerOption    `yaml:"build_container"`
	Version                     string                  `yaml:"version"`
	OpenTelemetryVersion        string                  `yaml:"opentelemetry_version"`
	OpenTelemetryContribVersion string                  `yaml:"opentelemetry_contrib_version"`
	GoVersion                   string                  `yaml:"go_version"`
	BinaryName                  string                  `yaml:"binary_name"`
	BuildTags                   string                  `yaml:"build_tags"`
	BoringCrypto                bool                    `yaml:"boringcrypto"`
	GoFIPS140                   string                  `yaml:"gofips140,omitempty"`
	DockerRepo                  string                  `yaml:"docker_repo"`
	Components                  *DistributionComponents `yaml:"components"`
	Replaces                    ComponentReplaces       `yaml:"replaces,omitempty"`
	CustomValues                map[string]any          `yaml:"custom_values,omitempty"`
	FeatureGates                FeatureGates            `yaml:"feature_gates,omitempty"`
	GoProxy                     string                  `yaml:"go_proxy,omitempty"`
	PermanentOCBDirectory       bool                    `yaml:"permanent_ocb_directory,omitempty"`
	VendorDependencies          bool                    `yaml:"vendor_dependencies,omitempty"`

	// CollectorCGO determines whether the Collector will be built with CGO.
	CollectorCGO         bool   `yaml:"collector_cgo,omitempty"`
	ComponentModuleBase  string `yaml:"component_module_base"`
	DistrogenVersion     string `yaml:"distrogen_version"`
	PrereleaseIdentifier string `yaml:"prerelease_identifier,omitempty"`

	OCBOutputDir string `yaml:"-"`
}

// RenderGoMajorVersion will parse the GoVersion in the spec and return a version without a patch
func (s *DistributionSpec) RenderGoMajorVersion() string {
	split := strings.Split(s.GoVersion, ".")
	if len(split) < 2 {
		return s.GoVersion
	}
	return fmt.Sprintf("%s.%s", split[0], split[1])
}

// Diff will compare two different DistributionSpecs.
func (s *DistributionSpec) Diff(s2 *DistributionSpec) bool {
	diff := cmp.Diff(s, s2)
	return diff != ""
}

// DetectDistributionToolChange will compare two distribution specs and return
// true if any of the distribution-level tools require an update.
func (s *DistributionSpec) DetectDistributionToolChange(original *DistributionSpec) bool {
	if !s.Diff(original) {
		return false
	}

	toolChangeRequired := s.OpenTelemetryVersion != original.OpenTelemetryVersion || s.GoVersion != original.GoVersion
	if toolChangeRequired {
		logger.Debug("detected required tool change")
	} else {
		logger.Debug("tools can be persisted")
	}
	return toolChangeRequired
}

// DetectProjectToolChange will compare two distribution specs and return
// true if any of the project-level tools require an update.
func (s *DistributionSpec) DetectProjectToolChange(original *DistributionSpec) bool {
	if !s.Diff(original) {
		return false
	}

	toolChangeRequired := s.OpenTelemetryVersion != original.OpenTelemetryVersion || s.DistrogenVersion != original.DistrogenVersion
	if toolChangeRequired {
		logger.Debug("detected required tool change")
	} else {
		logger.Debug("tools can be persisted")
	}
	return toolChangeRequired
}

var ErrQueryValueNotFound = errors.New("not found in spec")
var ErrQueryValueInvalid = errors.New("found in spec but unsupported type")

// Query will get a field from a loaded spec based on the yaml
// field name.
func (s *DistributionSpec) Query(field string) (string, error) {
	v := reflect.ValueOf(s).Elem()
	t := v.Type()

	for i := 0; i < t.NumField(); i++ {
		structField := t.Field(i)
		yamlTag := structField.Tag.Get("yaml")

		// Handle tags like "replaces,omitempty"
		tagName := strings.Split(yamlTag, ",")[0]

		if tagName == field {
			fieldValue := v.Field(i)
			// Convert the field value to string.
			// This handles basic types like string, int, bool.
			if fieldValue.IsValid() && fieldValue.CanInterface() {
				return fmt.Sprintf("%v", fieldValue.Interface()), nil
			}
			return "", fmt.Errorf("field '%s': %w", field, ErrQueryValueInvalid)
		}
	}
	return "", fmt.Errorf("field '%s': %w", field, ErrQueryValueNotFound)
}

var (
	ErrSpecValidationBoringCryptoWithoutCGO        = errors.New("boringcrypto build is not possible with collector_cgo turned off")
	ErrSpecValidationBoringCryptoWithoutDebian     = errors.New("boringcrypto is only possible with the debian build container")
	ErrSpecValidationBoringCryptoAndGoFIPS140      = errors.New("cannot enable both boringcrypto and gofips140")
	ErrSpecValidationInvalidGoFIPS140              = errors.New("invalid gofips140 value")
	ErrSpecValidationGoFIPS140WithPureGo           = errors.New("gofips140 cannot be combined with the purego build tag")
	ErrSpecValidationGoFIPS140UnsupportedGoVersion = errors.New("gofips140 requires go_version 1.24 or later")
	ErrSpecValidationVendorDepsWithoutPermanentOCB = errors.New("vendor_dependencies is only possible with permanent_ocb_directory set to true")
	ErrSpecValidationMissingOTelVersion            = errors.New("opentelemetry_version is required")
)

// GoFIPS140Enabled reports whether Go's native FIPS 140-3 mode (GOFIPS140) is
// enabled for this distribution.
func (s *DistributionSpec) GoFIPS140Enabled() bool {
	return s.GoFIPS140 != "" && s.GoFIPS140 != "off"
}

func (s *DistributionSpec) validateGoFIPS140() error {
	s.GoFIPS140 = strings.TrimSpace(s.GoFIPS140)
	if s.GoFIPS140 == "" {
		return nil
	}
	if !goFIPS140VersionRegex.MatchString(s.GoFIPS140) {
		return fmt.Errorf("%w: %q (expected off, latest, certified, inprocess, or vX.Y.Z)", ErrSpecValidationInvalidGoFIPS140, s.GoFIPS140)
	}
	if !s.GoFIPS140Enabled() {
		return nil
	}
	if s.BoringCrypto {
		return ErrSpecValidationBoringCryptoAndGoFIPS140
	}
	if slices.Contains(s.BuildTagsList(), "purego") {
		return ErrSpecValidationGoFIPS140WithPureGo
	}
	if s.GoVersion != "" && !goVersionSupportsFIPS140(s.GoVersion) {
		return fmt.Errorf("%w: got %s", ErrSpecValidationGoFIPS140UnsupportedGoVersion, s.GoVersion)
	}
	return nil
}

func goVersionSupportsFIPS140(goVersion string) bool {
	parts := strings.Split(strings.TrimPrefix(goVersion, "go"), ".")
	if len(parts) < 2 {
		return false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return false
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return false
	}
	return major > 1 || (major == 1 && minor >= 24)
}

// NewDistributionSpec loads the DistributionSpec from a yaml file.
func NewDistributionSpec(path string) (*DistributionSpec, error) {
	spec, err := yamlUnmarshalFromFile[DistributionSpec](path)
	if err != nil {
		return nil, err
	}

	if spec.BuildContainer == "" {
		spec.BuildContainer = Debian
	}

	// If BoringCrypto is set, CGO must be enabled and only the debian
	// build container can be used.
	if spec.BoringCrypto {
		// If CGO was manually set to false in the config, return a validation error.
		if !spec.CollectorCGO {
			return nil, ErrSpecValidationBoringCryptoWithoutCGO
		}
		// If build container is manually set to something other than debian, return a validation error.
		if spec.BuildContainer != Debian {
			return nil, fmt.Errorf("%w, build_container was set to %s", ErrSpecValidationBoringCryptoWithoutDebian, spec.BuildContainer)
		}
	}

	if err := spec.validateGoFIPS140(); err != nil {
		return nil, err
	}

	// The name of the spec.yaml file might be different from the binary name
	spec.Path = filepath.Base(path)

	if spec.OpenTelemetryVersion == "" {
		return nil, ErrSpecValidationMissingOTelVersion
	}

	// It is a rare case where the contrib version falls out of sync with
	// the canonical OpenTelemetry version, most of the time it is the same.
	if spec.OpenTelemetryContribVersion == "" {
		spec.OpenTelemetryContribVersion = spec.OpenTelemetryVersion
	}

	if err := warnRemovedSpecFields(path); err != nil {
		return nil, err
	}

	// If the PermanentOCBDirectory feature is not set,
	// default OCBOutputPath to a default value
	// that is properly gitignored in project mode.
	if !spec.PermanentOCBDirectory {
		spec.OCBOutputDir = tempOCBDirname
	} else {
		spec.OCBOutputDir = permanentOCBDirname
	}

	if spec.VendorDependencies && !spec.PermanentOCBDirectory {
		return nil, ErrSpecValidationVendorDepsWithoutPermanentOCB
	}

	return spec, nil
}

// removedSpecFields are fields that used to be part of DistributionSpec. YAML
// parsing is not strict, so they are parsed separately to warn about a spec
// that still carries them instead of silently ignoring the value.
type removedSpecFields struct {
	OpenTelemetryStableVersion        string `yaml:"opentelemetry_stable_version"`
	OpenTelemetryContribStableVersion string `yaml:"opentelemetry_contrib_stable_version"`
}

// warnRemovedSpecFields logs a warning for each removed field a spec still sets.
func warnRemovedSpecFields(path string) error {
	removed, err := yamlUnmarshalFromFile[removedSpecFields](path)
	if err != nil {
		return err
	}

	for field, value := range map[string]string{
		"opentelemetry_stable_version":         removed.OpenTelemetryStableVersion,
		"opentelemetry_contrib_stable_version": removed.OpenTelemetryContribStableVersion,
	} {
		if value == "" {
			continue
		}
		logger.Warn(
			"spec field is no longer used and will be ignored, stable versions are now read from the OpenTelemetry versions.yaml",
			slog.String("field", field),
			slog.String("value", value),
		)
	}
	return nil
}

// DistributionComponents is a set of components with RegistryComponent names
// that defines all the components included in this collector distribution.
type DistributionComponents struct {
	Receivers  []string `yaml:"receivers,omitempty"`
	Processors []string `yaml:"processors,omitempty"`
	Exporters  []string `yaml:"exporters,omitempty"`
	Connectors []string `yaml:"connectors,omitempty"`
	Extensions []string `yaml:"extensions,omitempty"`
	Providers  []string `yaml:"providers,omitempty"`
	Converters []string `yaml:"converters,omitempty"`
	// Telemetry is the name of the telemetry.Factory registry entry to use for
	// the Collector's internal telemetry. When empty, OCB's default
	// (otelconftelemetry) is used.
	Telemetry string `yaml:"telemetry,omitempty"`
}

// DistributionGenerator contains all the facilities to generate a distribution
// from a DistributionSpec.
type DistributionGenerator struct {
	Spec               *DistributionSpec
	GenerateDirName    string
	GeneratePath       string
	Registry           *Registry
	CustomTemplatesDir fs.FS
	FileMode           fs.FileMode

	cleanTools bool
}

// NewDistributionGenerator creates a DistributionGenerator.
func NewDistributionGenerator(spec *DistributionSpec, registry *Registry, forceGenerate bool) (*DistributionGenerator, error) {
	d := DistributionGenerator{
		Spec:     spec,
		Registry: registry,
		// -rw-r--r--
		FileMode: DefaultFileMode,
	}
	d.GenerateDirName = spec.Name

	cachedSpec, err := d.ReadCachedSpec()
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Debug(fmt.Sprintf("generated spec could not be read: %v", err))
			return nil, err
		}
	} else {
		// If we're not force generating, check if the spec changed
		// and short-circuit if we didn't.
		if !forceGenerate && !d.Spec.Diff(cachedSpec) {
			return nil, ErrNoDiff
		}

		// Check if the spec changes require reinstalling tools.
		d.cleanTools = d.Spec.DetectDistributionToolChange(cachedSpec)
	}

	tmpDir, err := os.MkdirTemp("", d.GenerateDirName)
	if err != nil {
		return nil, err
	}
	d.GeneratePath = tmpDir
	return &d, nil
}

// Generate will generate the distribution. It will generate the distribution
// in a temporary local directory, and upon there no errors in the generation
// will move it into the destination path.
func (d *DistributionGenerator) Generate() error {
	templateContext, err := NewTemplateContextFromSpec(d.Spec, d.Registry)
	if err != nil {
		return err
	}
	templates, err := GetDistributionTemplateSet(templateContext, d.FileMode)
	if err != nil {
		return err
	}

	if d.CustomTemplatesDir != nil {
		customTemplates, err := GetTemplateSetFromDir(d.CustomTemplatesDir, templateContext, d.FileMode)
		if err != nil {
			return err
		}

		// This merge means that any custom templates named the same as the embedded
		// defaults will overwrite the embedded version with the custom version.
		mapMerge(templates, customTemplates)
	}

	templates.RenameExceptionalTemplates(d.Spec)
	for _, tmpl := range templates {
		if err := tmpl.Render(d.GeneratePath); err != nil {
			return err
		}
	}
	if err := d.CacheSpec(); err != nil {
		return err
	}

	return nil
}

// CacheSpec renders the DistributionSpec in a yaml file that lives in the generated
// distribution. This is a human readable way to keep track of what spec was used for
// this existing generation, as well as a method of detecting whether a new generation
// needs to be done at all (if no spec changes no need to generate).
func (d *DistributionGenerator) CacheSpec() error {
	return yamlMarshalToFile(d.Spec, filepath.Join(d.GeneratePath, "spec.yaml"), d.FileMode)
}

func (d *DistributionGenerator) ReadCachedSpec() (*DistributionSpec, error) {
	return yamlUnmarshalFromFile[DistributionSpec](filepath.Join(d.GenerateDirName, "spec.yaml"))
}

// MoveGeneratedDirToWd performs the final step of the generation, moving the generated temp
// directory to the destination path. It tries to do this in a way where nothing is destroyed
// until everything is confirmed to work.
func (d *DistributionGenerator) MoveGeneratedDirToWd() (err error) {
	wd, err := os.Getwd()
	if err != nil {
		return err
	}

	generateDest := filepath.Join(wd, d.GenerateDirName)

	// Copy generated files to working directory.
	if err := copyDir(d.GeneratePath, generateDest); err != nil {
		return err
	}

	// If the spec change required tool reinstallation, clean up the
	// existing .tools directory in the generate destination.
	if d.cleanTools {
		toolsPath := filepath.Join(generateDest, ToolsDir)
		if err := os.RemoveAll(toolsPath); err != nil {
			return err
		}
	}

	return nil
}

type generatedFile struct {
	path    string
	content string
	checked bool
}

var ErrDistroFolderDoesNotExist = errors.New("distribution folder not generated")
var ErrDistroFolderDiff = errors.New("existing distro folder differs from generation")

// Compare will deeply compare the newly generated distro against the existing one.
func (d *DistributionGenerator) Compare() error {
	wd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("could not get working directory: %w", err)
	}

	_, err = os.Stat(d.GeneratePath)
	if err != nil {
		if os.IsNotExist(err) {
			panic(fmt.Sprintf("generated directory %s does not exist, if you see this it's a code error in distrogen", d.GeneratePath))
		}
		return wrapExitCodeError(
			unexpectErrExitCode,
			fmt.Errorf("could not stat generated directory: %w", err),
		)
	}
	generateDest := filepath.Join(wd, d.GenerateDirName)

	_, err = os.Stat(generateDest)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %s", ErrDistroFolderDoesNotExist, generateDest)
		}
		return wrapExitCodeError(
			unexpectErrExitCode,
			fmt.Errorf("could not stat existing distro directory: %w", err),
		)
	}

	logger.Debug("comparing ", d.GeneratePath, generateDest)

	generatedContent, err := d.getGeneratedFilesInDir(d.GeneratePath)
	if err != nil {
		return wrapExitCodeError(
			unexpectErrExitCode,
			fmt.Errorf("could not get generated files: %w", err),
		)
	}
	existingContent, err := d.getGeneratedFilesInDir(generateDest)
	if err != nil {
		return wrapExitCodeError(
			unexpectErrExitCode,
			fmt.Errorf("could not get existing files: %w", err),
		)
	}

	errs := make(CollectionError)
	for name, existingFile := range existingContent {
		generatedFile, ok := generatedContent[name]
		if !ok {
			errs[name] = fmt.Errorf("existing file not found in generated distribution")
			continue
		}
		existingFile.checked = true
		generatedFile.checked = true
		diff := cmp.Diff(existingFile.content, generatedFile.content)
		if diff != "" {
			errs[name] = fmt.Errorf("existing file differs from generated distribution:\n%s", diff)
		}
	}

	for name, generatedFile := range generatedContent {
		if !generatedFile.checked {
			errs[name] = fmt.Errorf("generated file not found in existing distribution")
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("%s: %w:\n\n%v", d.Spec.Name, ErrDistroFolderDiff, errs)
	}

	return nil
}

func (dg *DistributionGenerator) getGeneratedFilesInDir(dir string) (map[string]*generatedFile, error) {
	files := map[string]*generatedFile{}

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			return nil
		}

		// Don't include .tools directory in comparison.
		if strings.Contains(path, "/.tools/") {
			return nil
		}

		// Don't include the collector directory in comparison.
		if strings.Contains(path, "/"+permanentOCBDirname+"/") {
			return nil
		}

		if d.Name() == dg.Spec.BinaryName {
			return nil
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[d.Name()] = &generatedFile{
			path:    path,
			content: string(content),
		}
		return nil
	})

	return files, err
}

// Clean will remove the temporary directory used for generation.
func (d *DistributionGenerator) Clean() {
	if err := os.RemoveAll(d.GeneratePath); err != nil && !os.IsNotExist(err) {
		logger.Error("failed to clean generated directory", "err", err)
	}
}

type TemplateConstants struct {
	TempOCBDirname string
}

// TemplateContext is the context that will be passed into any default or user
// provided templates.
type TemplateContext struct {
	*DistributionSpec

	Receivers  RegistryComponents
	Processors RegistryComponents
	Exporters  RegistryComponents
	Extensions RegistryComponents
	Connectors RegistryComponents
	Providers  RegistryComponents
	Converters RegistryComponents
	Telemetry  *RegistryComponent

	SystemdServiceName  string
	SystemdConfFileName string

	Constants TemplateConstants
}

// NewTemplateContextFromSpec creates a TemplateContext from a DistributionSpec and a Registry.
// It is expected that this registry will be already merged with the registries provided by the
// user.
func NewTemplateContextFromSpec(spec *DistributionSpec, registry *Registry) (*TemplateContext, error) {
	context := TemplateContext{
		DistributionSpec: spec,
		Constants: TemplateConstants{
			TempOCBDirname: tempOCBDirname,
		},
	}

	otelVersion := otelComponentVersion{
		core:    spec.OpenTelemetryVersion,
		contrib: spec.OpenTelemetryContribVersion,
		modules: registry.moduleVersions,
	}

	errs := make(CollectionError)
	var err CollectionError
	context.Receivers, err = registry.Receivers.LoadAllComponents(spec.Components.Receivers, otelVersion)
	mapMerge(errs, err)
	context.Processors, err = registry.Processors.LoadAllComponents(spec.Components.Processors, otelVersion)
	mapMerge(errs, err)
	context.Exporters, err = registry.Exporters.LoadAllComponents(spec.Components.Exporters, otelVersion)
	mapMerge(errs, err)
	context.Connectors, err = registry.Connectors.LoadAllComponents(spec.Components.Connectors, otelVersion)
	mapMerge(errs, err)
	context.Extensions, err = registry.Extensions.LoadAllComponents(spec.Components.Extensions, otelVersion)
	mapMerge(errs, err)
	context.Providers, err = registry.Providers.LoadAllComponents(spec.Components.Providers, otelVersion)
	mapMerge(errs, err)
	context.Converters, err = registry.Converters.LoadAllComponents(spec.Components.Converters, otelVersion)
	mapMerge(errs, err)
	if name := spec.Components.Telemetry; name != "" {
		telemetry, terr := registry.Telemetry.LoadComponent(name, otelVersion)
		if terr != nil {
			errs[name] = terr
		}
		context.Telemetry = telemetry
	}

	context.SystemdServiceName = spec.BinaryName + ".service"
	context.SystemdConfFileName = spec.BinaryName + ".conf"

	if len(errs) > 0 {
		return nil, errs
	}
	return &context, nil
}

// RenderOCBTelemetry renders the optional top-level `telemetry:` stanza of
// the OCB manifest, or an empty string if the distribution uses OCB's default
// telemetry factory.
func (c *TemplateContext) RenderOCBTelemetry() string {
	if c.Telemetry == nil {
		return ""
	}
	return renderYaml(struct {
		Telemetry OCBManifestComponent `yaml:"telemetry"`
	}{c.Telemetry.GetOCBComponent()})
}

// FeatureGates is a list of feature gate names to enable in a
// collector.
type FeatureGates []string

// Render will render the feature gates in a comma separated list.
func (fgs FeatureGates) Render() string {
	// This case should never come up in template rendering,
	// but it's here as a backup in case.
	if len(fgs) == 0 {
		return ""
	}

	gates := ""
	for i, fg := range fgs {
		gates += fg
		if i < len(fgs)-1 {
			gates += ","
		}
	}
	return gates
}

// ComponentReplace is a Go module replacement that will be
// rendered into the OCB manifest.
type ComponentReplace struct {
	From   *GoModuleID `yaml:"from"`
	To     *GoModuleID `yaml:"to"`
	Reason string      `yaml:"reason"`
}

// String renders the component replace for an OCB manifest.
func (r *ComponentReplace) String() string {
	r.From.AllowBlankTag = true
	r.To.AllowBlankTag = true
	// This is pretty awkward and it would be nice to implement yaml.Marshaler
	// on here instead, but this was the only nice way I could find to render
	// the Reason field as a comment above the replacement entry.
	return fmt.Sprintf("# %s\n- %s => %s", r.Reason, r.From, r.To)
}

// ComponentReplaces is a collection of component replacements.
type ComponentReplaces []*ComponentReplace

// Render renders the component replaces all at once
// for an OCB manifest.
func (rs ComponentReplaces) Render() string {
	result := ""
	for _, r := range rs {
		result += fmt.Sprintf("%s\n", r)
	}
	return result
}

// copyDir recursively copies the contents of a source directory to a destination directory
// one file at a time. This is done deliberately to ensure that when updating the generated
// distribution, we only replace files that are actually distrogen-managed templates.
func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		dstPath := filepath.Join(dst, rel)

		if d.IsDir() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			return os.MkdirAll(dstPath, info.Mode())
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		srcFile, err := os.Open(path)
		if err != nil {
			return err
		}
		defer srcFile.Close()

		dstFile, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		defer dstFile.Close()

		if _, err := io.Copy(dstFile, srcFile); err != nil {
			return err
		}

		return nil
	})
}

func UpdateDistributionSpecFile(path string, fieldPath string, valueBytes []byte, isStdin bool) error {
	fieldParts := strings.Split(fieldPath, "::")

	specStruct := &DistributionSpec{}
	v := reflect.ValueOf(specStruct).Elem()
	t := v.Type()

	if err := validateSpecFieldPath(t, fieldParts, fieldPath); err != nil {
		return err
	}

	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	var node yaml.Node
	if err := yaml.Unmarshal(content, &node); err != nil {
		return err
	}

	if len(node.Content) == 0 || node.Content[0].Kind != yaml.MappingNode {
		return errors.New("invalid spec yaml format")
	}

	inputNode, err := createInputNode(valueBytes, isStdin)
	if err != nil {
		return err
	}

	targetNode, err := findTargetYamlNode(node.Content[0], fieldParts, path)
	if err != nil {
		return err
	}

	if targetNode.Kind == yaml.SequenceNode {
		targetNode.Content = append(targetNode.Content, inputNode)
	} else {
		*targetNode = *inputNode
	}

	clearStyle(&node)

	out, err := yaml.Marshal(&node)
	if err != nil {
		return err
	}

	return os.WriteFile(path, out, DefaultFileMode)
}

func BumpHotfix(specPath string, identifierOverride string) error {
	spec, err := yamlUnmarshalFromFile[DistributionSpec](specPath)
	if err != nil {
		return err
	}

	identifier := spec.PrereleaseIdentifier
	if identifierOverride != "" {
		identifier = identifierOverride
	}

	if identifier == "" {
		identifier = DefaultPrereleaseIdentifier
	}

	currentVersion := spec.Version
	var newVersion string

	// Match: Core(-Identifier.Counter)?
	matches := VersionRegex.FindStringSubmatch(currentVersion)
	if matches == nil {
		return fmt.Errorf("invalid version format: %s", currentVersion)
	}

	core := matches[1]
	existingId := matches[2]
	counterStr := matches[3]

	if existingId == identifier {
		counter, _ := strconv.Atoi(counterStr)
		newVersion = fmt.Sprintf("%s-%s.%d", core, identifier, counter+1)
	} else {
		coreParts := strings.Split(core, ".")
		patch, err := strconv.Atoi(coreParts[2])
		if err != nil {
			return fmt.Errorf("invalid patch version: %s", coreParts[2])
		}
		newVersion = fmt.Sprintf("%s.%s.%d-%s.0", coreParts[0], coreParts[1], patch+1, identifier)
	}

	return UpdateDistributionSpecFile(specPath, "version", []byte(newVersion), false)
}

func validateSpecFieldPath(t reflect.Type, fieldParts []string, fullPath string) error {
	currentType := t
	for _, part := range fieldParts {
		if currentType.Kind() == reflect.Pointer {
			currentType = currentType.Elem()
		}
		if currentType.Kind() != reflect.Struct {
			return fmt.Errorf("field '%s' is not a valid spec field", fullPath)
		}

		found := false
		for i := 0; i < currentType.NumField(); i++ {
			f := currentType.Field(i)
			yamlTag := f.Tag.Get("yaml")
			tagName := strings.Split(yamlTag, ",")[0]
			if tagName == part {
				if tagName == "-" {
					return fmt.Errorf("field '%s' cannot be updated", fullPath)
				}
				currentType = f.Type
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("field '%s' is not a valid spec field", fullPath)
		}
	}
	return nil
}

func createInputNode(valueBytes []byte, isStdin bool) (*yaml.Node, error) {
	if isStdin {
		var docNode yaml.Node
		if err := yaml.Unmarshal(valueBytes, &docNode); err != nil {
			return nil, fmt.Errorf("failed to parse stdin value: %w", err)
		}
		if len(docNode.Content) == 0 {
			return nil, errors.New("empty stdin value")
		}
		return docNode.Content[0], nil
	}
	return &yaml.Node{
		Kind:  yaml.ScalarNode,
		Value: string(valueBytes),
	}, nil
}

func findTargetYamlNode(currentNode *yaml.Node, fieldParts []string, path string) (*yaml.Node, error) {
	var targetNode *yaml.Node

	for partIndex, part := range fieldParts {
		if currentNode.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("node at '%s' is not a mapping", part)
		}

		found := false
		for i := 0; i < len(currentNode.Content); i += 2 {
			if currentNode.Content[i].Value == part {
				found = true
				if partIndex == len(fieldParts)-1 {
					targetNode = currentNode.Content[i+1]
				} else {
					currentNode = currentNode.Content[i+1]
				}
				break
			}
		}

		if !found {
			return nil, fmt.Errorf("field '%s' not found in %s", part, path)
		}
	}
	return targetNode, nil
}

func clearStyle(n *yaml.Node) {
	n.Style = 0
	for _, c := range n.Content {
		clearStyle(c)
	}
}

// BuildTagsList returns the build tags as a slice of strings, split by comma.
func (s *DistributionSpec) BuildTagsList() []string {
	if s.BuildTags == "" {
		return nil
	}
	tags := strings.Split(s.BuildTags, ",")
	var cleanTags []string
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t != "" {
			cleanTags = append(cleanTags, t)
		}
	}
	return cleanTags
}
