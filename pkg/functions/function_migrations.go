package functions

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/coreos/go-semver/semver"
	"gopkg.in/yaml.v2"

	"knative.dev/func/pkg/deployers"
)

var unknownFieldsOnce sync.Once

// Migrate applies any necessary migrations, returning a new migrated
// version of the function.  It is the caller's responsibility to
// .Write() the function to persist to disk. Additionally it will warn on
// up-to-date spec but wrong func.yaml (eg. extraneous fields)
//
// Migrations need the function as it was serialized, which Migrate reads
// from the func.yaml at f.Root. See migrate for functions without a Root.
func (f Function) Migrate() (migrated Function, err error) {
	var raw []byte
	if f.Root != "" {
		if raw, err = os.ReadFile(filepath.Join(f.Root, FunctionFile)); err != nil && !os.IsNotExist(err) {
			return f, err
		}
	}
	return f.migrate(raw)
}

// migrate applies any necessary migrations to f, whose serialized form (the
// content of its func.yaml) is raw. Migrations read the previous structure
// from raw, so a function needs no working tree to be migrated.
func (f Function) migrate(raw []byte) (migrated Function, err error) {
	// semver.New, used below, panics on a string it can not parse.
	if f.SpecVersion != "" {
		if _, err = semver.NewVersion(f.SpecVersion); err != nil {
			return f, fmt.Errorf("invalid specVersion %q: %w", f.SpecVersion, err)
		}
	}

	// Return immediately if the function indicates it has already been
	// migrated.
	if f.Migrated() {
		// Already at the latest spec: check for unknown fields
		if raw != nil {
			unknownFieldsOnce.Do(func() {
				var strict Function
				if strictErr := yaml.UnmarshalStrict(raw, &strict); strictErr != nil {
					fmt.Fprintf(os.Stderr, "Warning (unknown fields will be ignored):\n %v\n.\n", formatUnmarshalError(strictErr))
				}
			})
		}
		return f, nil
	}

	migrated = f // initially equivalent
	for _, m := range migrations {
		// Skip this migration if the current function's specVersion is not less than
		// the migration's applicable specVersion.
		if f.SpecVersion != "" && !semver.New(migrated.SpecVersion).LessThan(*semver.New(m.version)) {
			continue
		}
		// Apply this migration when the function's specVersion is less than that which
		// the migration will impart.
		migrated, err = m.migrate(migrated, raw, m)
		if err != nil {
			return // fail fast on any migration errors
		}
	}
	return
}

// migration is a migration which should be applied to function's whose version
// is below that indicated.
type migration struct {
	version string   // version before which this migration may be needed.
	migrate migrator // Migrator migrates.
}

// migrator is a function which returns a migrated copy of an inbound function.
// It receives the function's serialized form to read the previous structure.
type migrator func(f Function, raw []byte, m migration) (Function, error)

// unmarshalPrevious loads the pertinent parts of a previous schema version
// from the serialized function raw, on behalf of the named migration.
func unmarshalPrevious(raw []byte, migration string, previous interface{}) error {
	if raw == nil {
		return fmt.Errorf("migration '%s' error: the serialized function is required", migration)
	}
	if err := yaml.Unmarshal(raw, previous); err != nil {
		return fmt.Errorf("migration '%s' error: %w", migration, err)
	}
	return nil
}

// Migrated returns whether the function has been migrated to the highest
// level the currently executing system is aware of (or beyond).
// returns true.
func (f Function) Migrated() bool {
	// If the function has no specVersion, it is pre-migrations and is implicitly
	// not migrated.
	if f.SpecVersion == "" {
		return false
	}

	// lastMigration is the last registered migration.
	lastMigration := semver.New(LastSpecVersion())

	// Fail the migration test if the function's version is less than
	// the latest available.
	return !semver.New(f.SpecVersion).LessThan(*lastMigration)
}

// LastSpecVersion returns the string value for the most recent migration
func LastSpecVersion() string {
	return migrations[len(migrations)-1].version
}

// Migrations registry
// -------------------

// migrations are all migrators in ascending order.
// No two migrations may have the exact version number (introduce a patch
// version for the migration if necessary)
var migrations = []migration{
	{"0.19.0", migrateToCreationStamp},
	{"0.23.0", migrateToBuilderImages},
	{"0.25.0", migrateToSpecVersion},
	{"0.34.0", migrateToSpecsStructure},
	{"0.35.0", migrateFromInvokeStructure},
	{"0.36.0", migratePersistentVolumeTypoFixup},
	{"0.37.0", migrateGitToSource},
	{"0.38.0", migrateScaleToTopLevel},
	{"0.39.0", migrateToRecordedDeployer},
	{"0.40.0", migrateDeployerIntent},
	// New Migrations Here.
}

// Individual Migration implementations
// ------------------------------------

// migrateToCreationStamp
// The initial migration which brings a function from
// some unknown point in the past to the point at which it is versioned,
// migrated and includes a creation timestamp.  Without this migration,
// instantiation of old functions will fail with a "Function at path X not
// initialized" in func versions above v0.19.0
//
// This migration must be aware of the difference between a function which
// was previously created (but with no created stamp), and a function which
// exists only in memory and should legitimately fail the .Initialized() check.
// The only way to know is to check a side effect of earlier versions:
// are the `.Name` and `.Runtime` fields populated.  This was the way the
// `.Initialized` check was implemented prior to versioning being introduced, so
// it is equivalent logically to use this here as well.

// In summary:  if the creation stamp is zero, but name and runtime fields are
// populated, then this is an old function and should be migrated to having a
// created stamp.  Otherwise, this is an in-memory (new) function that is
// currently in the process of being created and as such need not be mutated
// to consider this migration having been evaluated.
func migrateToCreationStamp(f Function, _ []byte, m migration) (Function, error) {
	// For functions with no creation timestamp, but appear to have been pre-
	// existing, populate their created stamp and version.
	// Yes, it's a little gnarly, but bootstrapping into the loveliness of a
	// versioned/migrated system takes cleaning up the trash.
	if f.Created.IsZero() { // If there is no created stamp
		if f.Name != "" && f.Runtime != "" { // and it appears to be an old function
			f.Created = time.Now() // Migrate it to having a timestamp.
		}
	}
	f.SpecVersion = m.version // Record this migration was evaluated.
	return f, nil
}

// migrateToBuilderImages
// Prior to this migration, 'builder' and 'builders' attributes of a function
// were specific to buildpack builds.  In addition, the separation of the two
// fields was to facilitate the use of "named" inbuilt builders, which ended
// up not being necessary.  With the addition of the S2I builder implementation,
// it is necessary to differentiate builders for use when building via Pack vs
// builder for use when building with S2I.  Furthermore, now that the builder
// itself is a user-supplied parameter, the short-hand of calling builder images
// simply "builder" is not possible, since that term more correctly refers to
// the builder being used (S2I, pack, or some future implementation), while this
// field very specifically refers to the image the chosen builder should use
// (in leau of the inbuilt default).
//
// For an example of the situation:  the 'builder' member used to instruct the
// system to use that builder _image_ in all cases.  This of course restricts
// the system from being able to build with anything other than the builder
// implementation to which that builder image applies (pack or s2i).  Further,
// always including this value in the serialized func.yaml causes this value to
// be pegged/immutable (without manual intervention), which hampers our ability
// to change out the underlying builder image with future versions.
//
// The 'builder' and 'builders' members have therefore been removed in favor
// of 'builderImages', which is keyed by the short name of the builder
// implementation (currently 'pack' and 's2i').  Its existence is optional,
// with the default value being provided in the associated builder's impl.
// Should the value exist, this indicates the user has overridden the value,
// or is using a fully custom language pack.
//
// This migration allows pre-builder-image functions to load despite their
// inclusion of the now removed 'builder' member.  If the user had provided
// a customized builder image, that value is preserved as the builder image
// for the 'pack' builder in the new version (s2i did not exist prior).
// See associated unit tests.
func migrateToBuilderImages(f1 Function, raw []byte, m migration) (Function, error) {
	// Load the function using pertinent parts of the previous version's schema:
	f0 := migrateToBuilderImages_previousFunction{}
	if err := unmarshalPrevious(raw, "migrateToBuilderImages", &f0); err != nil {
		return f1, err
	}

	// At time of this migration, the default pack builder image for all language
	// runtimes is:
	defaultPackBuilderImage := "gcr.io/paketo-buildpacks/builder:base"

	// If the old function had defined something custom
	if f0.Builder != "" && f0.Builder != defaultPackBuilderImage {
		// carry it forward as the new pack builder image
		if f1.Build.BuilderImages == nil {
			f1.Build.BuilderImages = make(map[string]string)
		}
		f1.Build.BuilderImages["pack"] = f0.Builder
	}

	// Flag f1 as having had the migration applied
	f1.SpecVersion = m.version
	return f1, nil

}

// migrateToSpecVersion updates a func.yaml file to use SpecVersion
// instead of Version to track the migration numbers
func migrateToSpecVersion(f Function, raw []byte, m migration) (Function, error) {
	// Load the function func.yaml file
	f0 := migrateToSpecVersion_previousFunction{}
	if err := unmarshalPrevious(raw, "migrateToSpecVersion", &f0); err != nil {
		return f, err
	}

	f.SpecVersion = m.version
	return f, nil
}

// migrateToSpecsStructure migration makes sure use the sub-specs structs for build, run and deploy phases.
// To avoid unmarshalling issues with the old format this migration needs to be executed first.
// Further migrations will operate on this new struct with sub-specs
func migrateToSpecsStructure(f1 Function, raw []byte, m migration) (Function, error) {
	// Load the Function using pertinent parts of the previous version's schema:
	f0 := migrateToSpecs_previousFunction{}
	if err := unmarshalPrevious(raw, "migrateToSpecsStructure", &f0); err != nil {
		return f1, err
	}

	if f0.Git.URL != "" {
		f1.Build.Source.URL = f0.Git.URL
	}
	if f0.Git.Revision != "" {
		f1.Build.Source.Revision = f0.Git.Revision
	}
	if f0.Git.ContextDir != "" {
		f1.Build.Source.Dir = f0.Git.ContextDir
	}
	//Append BuilderImages from old format, without destroying previous migrations
	if f0.BuilderImages != nil {
		for k, v := range f0.BuilderImages {
			f1.Build.BuilderImages[k] = v
		}
	}
	if f0.Buildpacks != nil {
		f1.Build.Buildpacks = append(f1.Build.Buildpacks, f0.Buildpacks...)
	}
	if f0.BuildEnvs != nil {
		f1.Build.BuildEnvs = append(f1.Build.BuildEnvs, f0.BuildEnvs...)
	}

	if f0.Volumes != nil {
		f1.Run.Volumes = append(f1.Run.Volumes, f0.Volumes...)
	}

	if f0.Envs != nil {
		f1.Run.Envs = append(f1.Run.Envs, f0.Envs...)
	}

	if f0.Annotations != nil {
		for k, v := range f0.Annotations {
			f1.Deploy.Annotations[k] = v
		}
	}

	if f0.Options.Resources != nil {
		f1.Deploy.Options.Resources = f0.Options.Resources
	}

	// Any pre-0.34 top-level options.scale is left in the func.yaml for
	// migrateScaleToTopLevel to read and lift into the top-level scale field;
	// it is not staged onto Options here (Options no longer carries scale).

	if f0.Labels != nil {
		f1.Deploy.Labels = append(f1.Deploy.Labels, f0.Labels...)
	}

	if f0.HealthEndpoints.Readiness != "" {
		f1.Deploy.HealthEndpoints.Readiness = f0.HealthEndpoints.Readiness
	}

	if f0.HealthEndpoints.Liveness != "" {
		f1.Deploy.HealthEndpoints.Liveness = f0.HealthEndpoints.Liveness
	}

	f1.Deploy.Namespace = f0.Namespace
	f1.Build.Builder = f0.Builder
	f1.SpecVersion = m.version
	return f1, nil
}

// migrateFromInvokeStructure migrates functions prior 0.35.0 via changing
// the Invocation.format(string) to new Invoke(string) to minimalize func.yaml
// file. When Invoke now holds default value (http) it will not show up in
// func.yaml as the default value is implicitly expected. Otherwise if Invoke
// is non-default value, it will be written in func.yaml.
func migrateFromInvokeStructure(f1 Function, raw []byte, m migration) (Function, error) {
	// Load the Function using pertinent parts of the previous version's schema:
	f0 := migrateFromInvokeStructure_previousFunction{}
	if err := unmarshalPrevious(raw, "migrateFromInvokeStructure", &f0); err != nil {
		return f1, err
	}

	if f0.Invocation.Format != "" && f0.Invocation.Format != "http" {
		f1.Invoke = f0.Invocation.Format
	}

	// Flag f1 as having had the migration applied
	f1.SpecVersion = m.version
	return f1, nil
}

func migratePersistentVolumeTypoFixup(fn Function, raw []byte, m migration) (Function, error) {
	data := struct {
		Run struct {
			Volumes []struct {
				PersistentVolumeClaim *PersistentVolumeClaim `yaml:"presistentVolumeClaim"`
			} `yaml:"volumes,omitempty"`
		}
	}{}
	if err := unmarshalPrevious(raw, "migratePersistentVolumeTypoFixup", &data); err != nil {
		return fn, err
	}

	for idx, volume := range data.Run.Volumes {
		if volume.PersistentVolumeClaim != nil {
			fn.Run.Volumes[idx].PersistentVolumeClaim = volume.PersistentVolumeClaim
		}
	}
	fn.SpecVersion = m.version
	return fn, nil
}

// migrateGitToSource
// The repository a function is built from was build.git, with url, revision
// and contextDir. It is build.source, with url, revision and dir: the flags
// are --source, --revision and --source-dir, and nothing about the values
// is specific to git. The old keys are carried over; the next write stores
// the new ones.
func migrateGitToSource(fn Function, raw []byte, m migration) (Function, error) {
	// Before the specs structure (0.34.0), build was the build type as a
	// string, so the key is read loosely.
	data := struct {
		Build interface{} `yaml:"build"`
	}{}
	if err := unmarshalPrevious(raw, "migrateGitToSource", &data); err != nil {
		return fn, err
	}

	if fn.Build.Source.URL == "" {
		fn.Build.Source.URL = nestedString(data.Build, "git", "url")
	}
	if fn.Build.Source.Revision == "" {
		fn.Build.Source.Revision = nestedString(data.Build, "git", "revision")
	}
	if fn.Build.Source.Dir == "" {
		fn.Build.Source.Dir = nestedString(data.Build, "git", "contextDir")
	}
	fn.SpecVersion = m.version
	return fn, nil
}

// nestedString returns the string at the given path of keys within a
// decoded YAML value, or "" when the path does not lead to a string.
func nestedString(v interface{}, keys ...string) string {
	for _, key := range keys {
		m, ok := v.(map[interface{}]interface{})
		if !ok {
			return ""
		}
		v = m[key]
	}
	s, _ := v.(string)
	return s
}

// migrateScaleToTopLevel moves scale config from deploy.options.scale to the
// top-level scale field and moves the flat metric/target/utilization fields
// (from pre-0.38.0 func.yaml files) into the kpa sub-key.
func migrateScaleToTopLevel(f Function, raw []byte, m migration) (Function, error) {
	// Read the serialized func.yaml to capture pre-migration fields that no
	// longer deserialize under their current shape: the flat KPA fields
	// (Metric, Target, Utilization), which no longer exist on ScaleOptions.
	// Both scale locations are read: the current deploy.options.scale, and the
	// pre-0.34 top-level options.scale (still in raw when this runs -- see the
	// fallback below).
	type oldScale struct {
		Min         *int64   `yaml:"min,omitempty"`
		Max         *int64   `yaml:"max,omitempty"`
		Metric      *string  `yaml:"metric,omitempty"`
		Target      *float64 `yaml:"target,omitempty"`
		Utilization *float64 `yaml:"utilization,omitempty"`
	}
	type oldOptions struct {
		Scale *oldScale `yaml:"scale,omitempty"`
	}
	type oldDeploy struct {
		Options oldOptions `yaml:"options,omitempty"`
	}
	var disk struct {
		Deploy  oldDeploy     `yaml:"deploy,omitempty"`
		Options oldOptions    `yaml:"options,omitempty"`
		Scale   *ScaleOptions `yaml:"scale,omitempty"`
	}

	// As before, a func.yaml which cannot be read this way is not an error:
	// there is then nothing to lift.
	_ = yaml.Unmarshal(raw, &disk)

	// Prefer the current-spec location (deploy.options.scale). Fall back to the
	// pre-0.34 top-level options.scale: it is still in raw when this runs,
	// because each migration reads the original func.yaml and
	// migrateToSpecsStructure no longer stages that block onto Options
	// in-memory. Reading it here with oldScale (rather than through the current
	// ScaleOptions) also recovers the pre-0.34 flat metric/target/utilization
	// fields, which the specs migration would otherwise drop.
	old := disk.Deploy.Options.Scale
	if old == nil {
		old = disk.Options.Scale
	}

	if old != nil {
		newScale := &ScaleOptions{
			Min: old.Min,
			Max: old.Max,
		}

		// Lift the flat metric/target/utilization fields into scale.kpa for
		// every deployer, without inspecting the deployer. These were only ever
		// consumed by the knative deployer's setServiceOptions; raw reads only
		// min and keda only min/max, so both ignore them regardless -- there is
		// no correctness reason to gate the lift. A scale.kpa left on a
		// non-knative function is reported as an ignored-with-warning case at
		// deploy time (see warnScaleKpaIgnore), not dropped here.
		if old.Metric != nil || old.Target != nil || old.Utilization != nil {
			newScale.KPA = &KPAScaleOptions{
				Metric:      old.Metric,
				Target:      old.Target,
				Utilization: old.Utilization,
			}
		}

		// Only keep a top-level scale if something survived. A newScale with
		// all-nil fields -- e.g. a deploy.options.scale that was present but
		// empty -- would otherwise serialize as an empty "scale: {}" block on
		// the next write.
		if newScale.Min != nil || newScale.Max != nil || newScale.KPA != nil {
			f.Scale = newScale
		}
	}

	// If there was already a top-level scale in the file (shouldn't happen
	// in practice, but be defensive), the value in the file wins.
	if disk.Scale != nil {
		f.Scale = disk.Scale
	}

	// The old deploy.options.scale location no longer exists on the Options
	// struct, so it is dropped from the next write automatically -- nothing to
	// clear in-memory. deploy.deployer/deploy.expose keep their YAML tags and
	// are already populated by the primary unmarshal, so this migration leaves
	// them untouched.

	f.SpecVersion = m.version
	return f, nil
}

// migrateToRecordedDeployer records knative as the deployer of a function
// deployed before func.yaml recorded the deployer: it has a namespace but no
// deployer. func deployed such a function with knative, which it used whenever
// no deployer was given.
func migrateToRecordedDeployer(f Function, _ []byte, m migration) (Function, error) {
	if f.Deploy.Namespace != "" && f.Deploy.Deployer == "" {
		f.Deploy.Deployer = deployers.Knative
	}
	f.SpecVersion = m.version
	return f, nil
}

// migrateDeployerIntent recovers deployer intent for legacy functions which
// recorded the deployer only under deploy.deployer (the top-level deployer
// intent field did not exist before #3953). Without it, deleting such a
// function clears the observed Deploy.Deployer and the next deploy falls
// back to the default deployer. An explicitly recorded top-level deployer
// always wins: the migration only fills in missing intent, never overwriting
// it. The observed deploy.deployer keeps its YAML tag and stays populated
// by the primary unmarshal, so observed state is preserved.
func migrateDeployerIntent(f Function, _ []byte, m migration) (Function, error) {
	if f.Deployer == "" && f.Deploy.Deployer != "" {
		f.Deployer = f.Deploy.Deployer
	}
	f.SpecVersion = m.version
	return f, nil
}

// The pertinent aspects of the Function's schema prior the 1.0.0 version migrations
type migrateToSpecs_previousFunction struct {

	// Namespace into which the function is deployed on supported platforms.
	Namespace string `yaml:"namespace"`

	// Git stores information about remote git repository,
	// in case build type "git" is being used
	Git struct {
		URL        string `yaml:"url"`
		Revision   string `yaml:"revision"`
		ContextDir string `yaml:"contextDir"`
	} `yaml:"git"`

	// BuilderImages define optional explicit builder images to use by
	// builder implementations in leau of the in-code defaults.  They key
	// is the builder's short name.  For example:
	// builderImages:
	//   pack: example.com/user/my-pack-node-builder
	//   s2i: example.com/user/my-s2i-node-builder
	BuilderImages map[string]string `yaml:"builderImages,omitempty"`

	// Optional list of buildpacks to use when building the function
	Buildpacks []string `yaml:"buildpacks"`

	// Builder is the name of the subsystem that will complete the underlying
	// build (pack, s2i, etc)
	Builder string `yaml:"builder" jsonschema:"enum=pack,enum=s2i"`

	// List of volumes to be mounted to the function
	Volumes []Volume `yaml:"volumes"`

	// Build Env variables to be set
	BuildEnvs []Env `yaml:"buildEnvs"`

	// Env variables to be set
	Envs []Env `yaml:"envs"`

	// Map containing user-supplied annotations
	// Example: { "division": "finance" }
	Annotations map[string]string `yaml:"annotations"`

	// Options to be set on deployed function (scaling, etc.)
	Options Options `yaml:"options"`

	// Map of user-supplied labels
	Labels []Label `yaml:"labels"`

	// Health endpoints specified by the language pack
	HealthEndpoints HealthEndpoints `yaml:"healthEndpoints"`
}

// Functions prior to 0.25 will have a Version field
type migrateToSpecVersion_previousFunction struct {
	Version string `yaml:"version"`
}

// The pertinent aspects of the function schema prior to the builder images
// migration.
type migrateToBuilderImages_previousFunction struct {
	Builder string `yaml:"builder"`
}

// (Defined only for previous versions migration)
// Invocation defines hints on how to accomplish a function invocation.
type migrateFromInvokeStructure_invocation struct {
	Format string `yaml:"format,omitempty"`
}

// Functions prior to 0.35.0 will have Invocation.Format instead of Invoke
type migrateFromInvokeStructure_previousFunction struct {
	Invocation migrateFromInvokeStructure_invocation `yaml:"invocation,omitempty"`
}
