package k8s

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/dynamic"
	dynamicfakeclient "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
	"knative.dev/func/pkg/deployer"
	fn "knative.dev/func/pkg/functions"
)

func Test_SetHealthEndpoints(t *testing.T) {
	f := fn.Function{
		Name: "testing",
		Deploy: fn.DeploySpec{
			HealthEndpoints: fn.HealthEndpoints{
				Liveness:  "/lively",
				Readiness: "/readyAsIllEverBe",
			},
		},
	}
	c := corev1.Container{}
	SetHealthEndpoints(f, &c)
	got := c.LivenessProbe.HTTPGet.Path
	if got != "/lively" {
		t.Errorf("expected \"/lively\" but got %v", got)
	}
	got = c.ReadinessProbe.HTTPGet.Path
	if got != "/readyAsIllEverBe" {
		t.Errorf("expected \"readyAsIllEverBe\" but got %v", got)
	}
}

func Test_SetHealthEndpointDefaults(t *testing.T) {
	f := fn.Function{
		Name: "testing",
	}
	c := corev1.Container{}
	SetHealthEndpoints(f, &c)
	got := c.LivenessProbe.HTTPGet.Path
	if got != DefaultLivenessEndpoint {
		t.Errorf("expected \"%v\" but got %v", DefaultLivenessEndpoint, got)
	}
	got = c.ReadinessProbe.HTTPGet.Path
	if got != DefaultReadinessEndpoint {
		t.Errorf("expected \"%v\" but got %v", DefaultReadinessEndpoint, got)
	}
}

func Test_processValue(t *testing.T) {
	testEnvVarOld, testEnvVarOldExists := os.LookupEnv("TEST_KNATIVE_DEPLOYER")
	os.Setenv("TEST_KNATIVE_DEPLOYER", "VALUE_FOR_TEST_KNATIVE_DEPLOYER")
	defer func() {
		if testEnvVarOldExists {
			os.Setenv("TEST_KNATIVE_DEPLOYER", testEnvVarOld)
		} else {
			os.Unsetenv("TEST_KNATIVE_DEPLOYER")
		}
	}()

	unsetVarOld, unsetVarOldExists := os.LookupEnv("UNSET_VAR")
	os.Unsetenv("UNSET_VAR")
	defer func() {
		if unsetVarOldExists {
			os.Setenv("UNSET_VAR", unsetVarOld)
		}
	}()

	tests := []struct {
		name    string
		arg     string
		want    string
		wantErr bool
	}{
		{name: "simple value", arg: "A_VALUE", want: "A_VALUE", wantErr: false},
		{name: "using envvar value", arg: "{{ env:TEST_KNATIVE_DEPLOYER }}", want: "VALUE_FOR_TEST_KNATIVE_DEPLOYER", wantErr: false},
		{name: "bad context", arg: "{{secret:S}}", want: "", wantErr: true},
		{name: "unset envvar", arg: "{{env:SOME_UNSET_VAR}}", want: "", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := processLocalEnvValue(test.arg)
			if (err != nil) != test.wantErr {
				t.Errorf("processValue() error = %v, wantErr %v", err, test.wantErr)
				return
			}
			if got != test.want {
				t.Errorf("processValue() got = %v, want %v", got, test.want)
			}
		})
	}
}

func Test_ImagePullSecrets(t *testing.T) {
	t.Run("empty secret returns nil", func(t *testing.T) {
		refs := ImagePullSecrets("")
		if refs != nil {
			t.Errorf("expected nil, got %v", refs)
		}
	})

	t.Run("non-empty secret returns single reference", func(t *testing.T) {
		refs := ImagePullSecrets("my-secret")
		if len(refs) != 1 {
			t.Fatalf("expected 1 reference, got %d", len(refs))
		}
		if refs[0].Name != "my-secret" {
			t.Errorf("expected name 'my-secret', got '%s'", refs[0].Name)
		}
	})
}

func testMeta(t *testing.T, f fn.Function) (map[string]string, map[string]string) {
	t.Helper()
	labels, err := deployer.GenerateCommonLabels(f, nil)
	if err != nil {
		t.Fatal(err)
	}
	return labels, deployer.GenerateCommonAnnotations(f, nil, false, KubernetesDeployerName)
}

func Test_generateDeployment_ImagePullSecret(t *testing.T) {
	d := &Deployer{}

	t.Run("with image pull secret", func(t *testing.T) {
		f := fn.Function{
			Name: "test-func",
			Deploy: fn.DeploySpec{
				Image:           "registry.example.com/test:latest",
				ImagePullSecret: "my-registry-secret",
			},
		}
		rs, rcm, rpvc := sets.New[string](), sets.New[string](), sets.New[string]()
		labels, anns := testMeta(t, f)
		deployment, err := d.generateDeployment(f, "default", labels, anns, &rs, &rcm, &rpvc)
		if err != nil {
			t.Fatal(err)
		}
		secrets := deployment.Spec.Template.Spec.ImagePullSecrets
		if len(secrets) != 1 || secrets[0].Name != "my-registry-secret" {
			t.Errorf("expected ImagePullSecrets [{my-registry-secret}], got %v", secrets)
		}
	})

	t.Run("without image pull secret", func(t *testing.T) {
		f := fn.Function{
			Name: "test-func",
			Deploy: fn.DeploySpec{
				Image: "registry.example.com/test:latest",
			},
		}
		rs, rcm, rpvc := sets.New[string](), sets.New[string](), sets.New[string]()
		labels, anns := testMeta(t, f)
		deployment, err := d.generateDeployment(f, "default", labels, anns, &rs, &rcm, &rpvc)
		if err != nil {
			t.Fatal(err)
		}
		secrets := deployment.Spec.Template.Spec.ImagePullSecrets
		if secrets != nil {
			t.Errorf("expected no ImagePullSecrets, got %v", secrets)
		}
	})
}

func TestFindSecretForPath(t *testing.T) {
	secret := "my-cluster-ca"
	path := "/etc/kafka/ca"
	volumes := []fn.Volume{
		{Secret: &secret, Path: &path},
	}

	name, key := FindSecretForPath("/etc/kafka/ca/ca.crt", volumes)
	if name != "my-cluster-ca" || key != "ca.crt" {
		t.Errorf("got (%q, %q), want (my-cluster-ca, ca.crt)", name, key)
	}

	name, _ = FindSecretForPath("/other/path", volumes)
	if name != "" {
		t.Errorf("expected empty for non-matching path, got %q", name)
	}

	// Sibling directory sharing a prefix must not match (e.g. "/etc/kafka/ca"
	// is not a parent of "/etc/kafka/cab/ca.crt").
	name, _ = FindSecretForPath("/etc/kafka/cab/ca.crt", volumes)
	if name != "" {
		t.Errorf("expected empty for sibling-directory path, got %q", name)
	}

	// certPath equal to the mount path names the directory, not a file in
	// it: no valid Secret data key, so this must not match.
	name, _ = FindSecretForPath("/etc/kafka/ca", volumes)
	if name != "" {
		t.Errorf("expected empty when certPath is the mount path itself, got %q", name)
	}

	// A cert nested more than one level deep resolves to a rel containing a
	// separator, which isn't a valid Secret data key either.
	name, _ = FindSecretForPath("/etc/kafka/ca/sub/ca.crt", volumes)
	if name != "" {
		t.Errorf("expected empty for a cert nested more than one level deep, got %q", name)
	}

	// A Secret mounted at the root resolves a cert sitting directly under it.
	rootSecret := "root-ca"
	rootPath := "/"
	rootVolumes := []fn.Volume{{Secret: &rootSecret, Path: &rootPath}}
	name, key = FindSecretForPath("/ca.crt", rootVolumes)
	if name != "root-ca" || key != "ca.crt" {
		t.Errorf("root mount: got (%q, %q), want (root-ca, ca.crt)", name, key)
	}
}

// mountNames returns the volume names of a set of mounts, for order-independent
// comparison in the helper tests below.
// TestKafkaSidecarVolumeMounts exercises the sidecar mount selection in
// isolation. The security property (the TLS private key never reaching the user
// container) is verified end-to-end in Test_generateDeployment_KafkaSidecar;
// this covers the helper's own branches directly: the nil guards, the
// no-backing-Secret path, and dedup when one Secret backs several cert paths.
func TestKafkaSidecarVolumeMounts(t *testing.T) {
	caSecret, clientSecret, appSecret := "kafka-ca", "kafka-client", "app-config"
	caPath, clientPath, appPath := "/etc/kafka/ca", "/etc/kafka/client", "/etc/app"
	volumes := []fn.Volume{
		{Secret: &caSecret, Path: &caPath},
		{Secret: &clientSecret, Path: &clientPath},
		{Secret: &appSecret, Path: &appPath},
	}
	// Build the mount set with the real ProcessVolumes rather than by hand, so
	// the fixture can't silently drift from how the deployer actually names
	// secret volume mounts.
	rs, rcm, rpvc := sets.New[string](), sets.New[string](), sets.New[string]()
	_, allMounts, err := ProcessVolumes(volumes, &rs, &rcm, &rpvc)
	if err != nil {
		t.Fatal(err)
	}

	// These guards return "nothing selected"; both callers treat a nil and an
	// empty slice identically (excludeVolumeMounts checks len, and the sidecar's
	// VolumeMounts is omitempty), so assert on length, not nil, to avoid
	// breaking on a refactor that returns an empty slice.
	t.Run("nil kafka selects nothing", func(t *testing.T) {
		if got := kafkaSidecarVolumeMounts(nil, volumes, allMounts); len(got) != 0 {
			t.Errorf("expected no mounts for nil kafka, got %+v", got)
		}
	})

	t.Run("nil TLS selects nothing", func(t *testing.T) {
		k := &fn.KafkaConfig{Brokers: "b:9092", Topic: "t", ConsumerGroup: "g"}
		if got := kafkaSidecarVolumeMounts(k, volumes, allMounts); len(got) != 0 {
			t.Errorf("expected no mounts when TLS is unset, got %+v", got)
		}
	})

	t.Run("TLS with no cert paths selects nothing", func(t *testing.T) {
		k := &fn.KafkaConfig{TLS: &fn.KafkaTLS{SkipVerify: true}}
		if got := kafkaSidecarVolumeMounts(k, volumes, allMounts); len(got) != 0 {
			t.Errorf("expected no mounts when no cert path is set, got %+v", got)
		}
	})

	t.Run("cert path with no backing Secret selects nothing", func(t *testing.T) {
		// The cert path resolves to no Secret volume, so there is nothing to mount.
		k := &fn.KafkaConfig{TLS: &fn.KafkaTLS{CACert: "/nowhere/ca.crt"}}
		if got := kafkaSidecarVolumeMounts(k, volumes, allMounts); len(got) != 0 {
			t.Errorf("expected no mounts when the cert path has no backing Secret, got %+v", got)
		}
	})

	t.Run("selects only the Secret that backs the cert", func(t *testing.T) {
		k := &fn.KafkaConfig{TLS: &fn.KafkaTLS{CACert: "/etc/kafka/ca/ca.crt"}}
		got := kafkaSidecarVolumeMounts(k, volumes, allMounts)
		// Compare whole mounts (name AND path), not just names, so a helper that
		// dropped MountPath would fail here, not only in the end-to-end test.
		want := []corev1.VolumeMount{allMounts[0]} // the CA secret's mount
		if !reflect.DeepEqual(got, want) {
			t.Errorf("selected mounts = %+v, want %+v", got, want)
		}
	})

	t.Run("one Secret backing both client cert and key is selected once", func(t *testing.T) {
		// Mutual TLS: the client cert and key sit in the same Secret directory, so
		// both resolve to the one secret volume; it must not be selected twice.
		k := &fn.KafkaConfig{TLS: &fn.KafkaTLS{
			CACert:     "/etc/kafka/ca/ca.crt",
			ClientCert: "/etc/kafka/client/tls.crt",
			ClientKey:  "/etc/kafka/client/tls.key",
		}}
		got := kafkaSidecarVolumeMounts(k, volumes, allMounts)
		// The one client Secret backs both cert and key, so it is selected once: the
		// result is exactly the CA and client mounts (whole mounts, in input order),
		// not the client mount twice.
		want := []corev1.VolumeMount{allMounts[0], allMounts[1]}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("selected mounts = %+v, want %+v", got, want)
		}
	})
}

// TestExcludeVolumeMounts covers the user-container filter directly: the
// empty-exclude fast path, dropping by volume name (so every mount of an
// excluded volume is removed, not just one), and leaving unrelated mounts.
func TestExcludeVolumeMounts(t *testing.T) {
	// One Secret ("secret-kafka-client") mounted at two paths, plus an unrelated
	// application mount. This exercises excludeVolumeMounts' documented behavior --
	// dropping every mount of an excluded volume by name -- when handed a partial
	// exclude list that names only one of the two paths. (The sole production caller
	// passes the full sidecar mount set, and kafkaSidecarVolumeMounts already returns
	// every mount of a backing volume, so there path- and name-based exclusion would
	// behave identically; this pins the helper's behavior in isolation.)
	all := []corev1.VolumeMount{
		{Name: "secret-kafka-client", MountPath: "/etc/kafka/client"},
		{Name: "secret-kafka-client", MountPath: "/mnt/also-client"},
		{Name: "secret-app-config", MountPath: "/etc/app"},
	}

	t.Run("empty exclude returns all unchanged", func(t *testing.T) {
		// Compare element-by-element, not just length: the fast path must return
		// the input mounts unchanged, not a same-sized set of different mounts.
		got := excludeVolumeMounts(all, nil)
		if !reflect.DeepEqual(got, all) {
			t.Fatalf("expected all mounts unchanged %+v, got %+v", all, got)
		}
	})

	t.Run("exclude drops every mount of the named volume", func(t *testing.T) {
		exclude := []corev1.VolumeMount{{Name: "secret-kafka-client", MountPath: "/etc/kafka/client"}}
		got := excludeVolumeMounts(all, exclude)
		// Both /etc/kafka/client and /mnt/also-client are backed by the excluded
		// volume, so neither may survive; only the app mount remains. Compare the whole
		// mount so a dropped MountPath is caught here too.
		want := []corev1.VolumeMount{all[2]}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("exclude result = %+v, want %+v", got, want)
		}
	})

	t.Run("excluding an absent volume keeps everything", func(t *testing.T) {
		exclude := []corev1.VolumeMount{{Name: "secret-not-present"}}
		got := excludeVolumeMounts(all, exclude)
		// Compare element-by-element: an absent exclude must return the input mounts
		// unchanged, not merely a same-sized set of different mounts.
		if !reflect.DeepEqual(got, all) {
			t.Errorf("excluding an absent volume must keep all mounts unchanged, got %+v", got)
		}
	})
}

func Test_generateDeployment_KafkaSidecar(t *testing.T) {
	d := &Deployer{}

	hasEnv := func(c corev1.Container, name string) bool {
		for _, e := range c.Env {
			if e.Name == name {
				return true
			}
		}
		return false
	}
	envValue := func(c corev1.Container, name string) string {
		for _, e := range c.Env {
			if e.Name == name {
				return e.Value
			}
		}
		return ""
	}
	containerByName := func(dep *appsv1.Deployment, name string) *corev1.Container {
		for i := range dep.Spec.Template.Spec.Containers {
			if dep.Spec.Template.Spec.Containers[i].Name == name {
				return &dep.Spec.Template.Spec.Containers[i]
			}
		}
		return nil
	}

	t.Run("no kafka: single container, no kafka envs", func(t *testing.T) {
		f := fn.Function{Name: "test-func", Deploy: fn.DeploySpec{Image: "img:latest"}}
		rs, rcm, rpvc := sets.New[string](), sets.New[string](), sets.New[string]()
		labels, anns := testMeta(t, f)
		dep, err := d.generateDeployment(f, "default", labels, anns, &rs, &rcm, &rpvc)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(dep.Spec.Template.Spec.Containers); got != 1 {
			t.Fatalf("expected 1 container, got %d", got)
		}
		user := containerByName(dep, "user-container")
		if user == nil {
			t.Fatal("user-container not found")
		}
		if hasEnv(*user, "FUNC_TRANSPORT") || hasEnv(*user, "KAFKA_BROKERS") {
			t.Error("function container must not carry Kafka env when Kafka is unconfigured")
		}
	})

	t.Run("kafka configured: sidecar injected, function stays plain", func(t *testing.T) {
		f := fn.Function{
			Name:    "test-func",
			Runtime: "go",
			Invoke:  "cloudevent",
			Deploy:  fn.DeploySpec{Image: "img:latest"},
			Run: fn.RunSpec{
				Kafka: &fn.KafkaConfig{
					Brokers:       "broker:9092",
					Topic:         "my-topic",
					ConsumerGroup: "my-group",
				},
			},
		}
		rs, rcm, rpvc := sets.New[string](), sets.New[string](), sets.New[string]()
		labels, anns := testMeta(t, f)
		dep, err := d.generateDeployment(f, "default", labels, anns, &rs, &rcm, &rpvc)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(dep.Spec.Template.Spec.Containers); got != 2 {
			t.Fatalf("expected 2 containers (function + kafka sidecar), got %d", got)
		}

		// The function container must remain a plain CE server: no Kafka env,
		// no FUNC_TRANSPORT.
		user := containerByName(dep, "user-container")
		if user == nil {
			t.Fatal("user-container not found")
		}
		if hasEnv(*user, "FUNC_TRANSPORT") || hasEnv(*user, "KAFKA_BROKERS") {
			t.Error("function container must not carry Kafka env in the sidecar model")
		}

		// The sidecar owns Kafka.
		sc := containerByName(dep, KafkaSidecarName)
		if sc == nil {
			t.Fatalf("%q container not found", KafkaSidecarName)
		}
		if sc.Image != DefaultKafkaRuntimeImage {
			t.Errorf("sidecar image = %q, want %q", sc.Image, DefaultKafkaRuntimeImage)
		}
		if got := envValue(*sc, "FUNCTION_TARGET"); got != kafkaFunctionTarget {
			t.Errorf("FUNCTION_TARGET = %q, want %q", got, kafkaFunctionTarget)
		}
		if got := envValue(*sc, "KAFKA_BROKERS"); got != "broker:9092" {
			t.Errorf("KAFKA_BROKERS = %q, want broker:9092", got)
		}
		if hasEnv(*sc, "FUNC_TRANSPORT") {
			t.Error("sidecar must not carry FUNC_TRANSPORT (in-process selector is retired)")
		}
		if sc.ReadinessProbe == nil || sc.ReadinessProbe.HTTPGet == nil ||
			sc.ReadinessProbe.HTTPGet.Port.IntValue() != kafkaRuntimeHealthPort {
			t.Errorf("sidecar readiness probe should target port %d", kafkaRuntimeHealthPort)
		}
		if sc.LivenessProbe == nil || sc.LivenessProbe.HTTPGet == nil ||
			sc.LivenessProbe.HTTPGet.Port.IntValue() != kafkaRuntimeHealthPort {
			t.Errorf("sidecar liveness probe should target port %d", kafkaRuntimeHealthPort)
		}
		// A startupProbe must defer liveness until the runtime's health server is
		// up (it starts serving only after waiting for the function target). Its
		// window must comfortably exceed the runtime's target wait so a slow
		// (e.g. JVM) cold start is not restart-looped before it can come up.
		if sc.StartupProbe == nil || sc.StartupProbe.HTTPGet == nil {
			t.Fatal("sidecar must have a startupProbe so slow functions aren't restart-looped")
		}
		if sc.StartupProbe.HTTPGet.Path != DefaultLivenessEndpoint ||
			sc.StartupProbe.HTTPGet.Port.IntValue() != kafkaRuntimeHealthPort {
			t.Errorf("startupProbe should target %s on port %d, got %s on %d",
				DefaultLivenessEndpoint, kafkaRuntimeHealthPort,
				sc.StartupProbe.HTTPGet.Path, sc.StartupProbe.HTTPGet.Port.IntValue())
		}
		if window := sc.StartupProbe.PeriodSeconds * sc.StartupProbe.FailureThreshold; window < 60 {
			t.Errorf("startupProbe window = %ds, want >= 60s to cover the runtime's target wait", window)
		}
	})

	t.Run("image override via env", func(t *testing.T) {
		t.Setenv(kafkaRuntimeImageEnv, "example.com/custom:v1")
		f := fn.Function{
			Name:   "test-func",
			Deploy: fn.DeploySpec{Image: "img:latest"},
			Run: fn.RunSpec{
				Kafka: &fn.KafkaConfig{Brokers: "b:9092", Topic: "t", ConsumerGroup: "g"},
			},
		}
		rs, rcm, rpvc := sets.New[string](), sets.New[string](), sets.New[string]()
		labels, anns := testMeta(t, f)
		dep, err := d.generateDeployment(f, "default", labels, anns, &rs, &rcm, &rpvc)
		if err != nil {
			t.Fatal(err)
		}
		sc := containerByName(dep, KafkaSidecarName)
		if sc == nil {
			t.Fatal("kafka sidecar not found")
		}
		if sc.Image != "example.com/custom:v1" {
			t.Errorf("sidecar image = %q, want example.com/custom:v1", sc.Image)
		}
	})

	t.Run("kafka tls: cert volumes isolated to the sidecar, app volume stays", func(t *testing.T) {
		// Two separate credential volumes -- a CA bundle and a client cert/key
		// pair (mutual TLS) -- plus one unrelated application volume. The client
		// key in particular must never reach user-container.
		caPath, caSecret := "/etc/kafka/ca", "kafka-ca"
		clientPath, clientSecret := "/etc/kafka/client", "kafka-client"
		appPath, appSecret := "/etc/app", "app-config"
		mountPaths := func(c *corev1.Container) map[string]bool {
			m := map[string]bool{}
			for _, vm := range c.VolumeMounts {
				m[vm.MountPath] = true
			}
			return m
		}
		f := fn.Function{
			Name:   "test-func",
			Deploy: fn.DeploySpec{Image: "img:latest"},
			Run: fn.RunSpec{
				Kafka: &fn.KafkaConfig{
					Brokers: "b:9092", Topic: "t", ConsumerGroup: "g",
					SecurityProtocol: "SSL",
					TLS: &fn.KafkaTLS{
						CACert:     "/etc/kafka/ca/ca.crt",
						ClientCert: "/etc/kafka/client/tls.crt",
						ClientKey:  "/etc/kafka/client/tls.key",
					},
				},
				Volumes: []fn.Volume{
					{Secret: &caSecret, Path: &caPath},
					{Secret: &clientSecret, Path: &clientPath},
					{Secret: &appSecret, Path: &appPath},
				},
			},
		}
		rs, rcm, rpvc := sets.New[string](), sets.New[string](), sets.New[string]()
		labels, anns := testMeta(t, f)
		dep, err := d.generateDeployment(f, "default", labels, anns, &rs, &rcm, &rpvc)
		if err != nil {
			t.Fatal(err)
		}

		// The sidecar must receive both Kafka cert volumes and none of the
		// unrelated application volumes.
		sc := containerByName(dep, KafkaSidecarName)
		if sc == nil {
			t.Fatal("kafka sidecar not found")
		}
		scMounts := mountPaths(sc)
		if !scMounts[caPath] || !scMounts[clientPath] {
			t.Errorf("sidecar should mount both Kafka cert volumes, got %+v", sc.VolumeMounts)
		}
		if scMounts[appPath] {
			t.Error("sidecar must not receive unrelated application volumes")
		}

		// Conversely, the function (user) container must NOT receive either Kafka
		// TLS volume: that credential material (notably the client private key)
		// belongs to the sidecar only. The unrelated application volume stays.
		uc := containerByName(dep, "user-container")
		if uc == nil {
			t.Fatal("user-container not found")
		}
		ucMounts := mountPaths(uc)
		if ucMounts[caPath] || ucMounts[clientPath] {
			t.Errorf("user-container must not receive Kafka TLS cert/key volumes, got %+v", uc.VolumeMounts)
		}
		if !ucMounts[appPath] {
			t.Errorf("user-container should still mount the application volume %q; got %+v", appPath, uc.VolumeMounts)
		}

		// The pod-level volume list still carries every volume so each container
		// that mounts one can find it.
		volNames := map[string]bool{}
		for _, v := range dep.Spec.Template.Spec.Volumes {
			volNames[v.Name] = true
		}
		for _, want := range []string{"secret-" + caSecret, "secret-" + clientSecret, "secret-" + appSecret} {
			if !volNames[want] {
				t.Errorf("pod volumes should include %q, got %+v", want, dep.Spec.Template.Spec.Volumes)
			}
		}
	})

	t.Run("kafka tls: credential secret mounted at a second path stays off user-container", func(t *testing.T) {
		// A single Secret carrying the client key is mounted at two paths: the
		// cert path referenced by run.kafka.tls, and a second, unrelated path.
		// ProcessVolumes creates one volume for the Secret but a mount per path,
		// so excluding only the cert-path mount would leave the second mount --
		// backed by the same volume -- on user-container and re-expose the key.
		// Neither mount may reach user-container.
		certPath := "/etc/kafka/client"
		secondPath := "/mnt/also-client"
		clientSecret := "kafka-client"
		mountPaths := func(c *corev1.Container) map[string]bool {
			m := map[string]bool{}
			for _, vm := range c.VolumeMounts {
				m[vm.MountPath] = true
			}
			return m
		}
		f := fn.Function{
			Name:   "test-func",
			Deploy: fn.DeploySpec{Image: "img:latest"},
			Run: fn.RunSpec{
				Kafka: &fn.KafkaConfig{
					Brokers: "b:9092", Topic: "t", ConsumerGroup: "g",
					SecurityProtocol: "SSL",
					TLS: &fn.KafkaTLS{
						ClientCert: "/etc/kafka/client/tls.crt",
						ClientKey:  "/etc/kafka/client/tls.key",
					},
				},
				Volumes: []fn.Volume{
					{Secret: &clientSecret, Path: &certPath},
					{Secret: &clientSecret, Path: &secondPath},
				},
			},
		}
		rs, rcm, rpvc := sets.New[string](), sets.New[string](), sets.New[string]()
		labels, anns := testMeta(t, f)
		dep, err := d.generateDeployment(f, "default", labels, anns, &rs, &rcm, &rpvc)
		if err != nil {
			t.Fatal(err)
		}

		uc := containerByName(dep, "user-container")
		if uc == nil {
			t.Fatal("user-container not found")
		}
		ucMounts := mountPaths(uc)
		if ucMounts[certPath] || ucMounts[secondPath] {
			t.Errorf("user-container must not mount the client-key secret at any path, got %+v", uc.VolumeMounts)
		}
	})

	t.Run("kafka tls: volume at a parent dir of the cert path stays on user-container", func(t *testing.T) {
		// A PVC is mounted at /data and the Kafka cert Secret at /data/certs, so
		// /data is an ancestor directory of the cert path /data/certs/ca.crt. Only
		// the Secret actually backs the cert; the PVC must not be swept into the
		// sidecar set and removed from the function container. This is the
		// regression guard for #4093.
		pvcClaim := "data-pvc"
		pvcPath := "/data"
		certSecret := "kafka-cert"
		certPath := "/data/certs"
		mountPaths := func(c *corev1.Container) map[string]bool {
			m := map[string]bool{}
			for _, vm := range c.VolumeMounts {
				m[vm.MountPath] = true
			}
			return m
		}
		f := fn.Function{
			Name:   "test-func",
			Deploy: fn.DeploySpec{Image: "img:latest"},
			Run: fn.RunSpec{
				Kafka: &fn.KafkaConfig{
					Brokers: "b:9092", Topic: "t", ConsumerGroup: "g",
					SecurityProtocol: "SSL",
					TLS:              &fn.KafkaTLS{CACert: "/data/certs/ca.crt"},
				},
				Volumes: []fn.Volume{
					{PersistentVolumeClaim: &fn.PersistentVolumeClaim{ClaimName: &pvcClaim}, Path: &pvcPath},
					{Secret: &certSecret, Path: &certPath},
				},
			},
		}
		rs, rcm, rpvc := sets.New[string](), sets.New[string](), sets.New[string]()
		labels, anns := testMeta(t, f)
		dep, err := d.generateDeployment(f, "default", labels, anns, &rs, &rcm, &rpvc)
		if err != nil {
			t.Fatal(err)
		}

		// The sidecar receives only the cert Secret, never the parent PVC.
		sc := containerByName(dep, KafkaSidecarName)
		if sc == nil {
			t.Fatal("kafka sidecar not found")
		}
		scMounts := mountPaths(sc)
		if !scMounts[certPath] {
			t.Errorf("sidecar should mount the cert secret at %q, got %+v", certPath, sc.VolumeMounts)
		}
		if scMounts[pvcPath] {
			t.Errorf("sidecar must not receive the PVC mounted at a parent dir %q, got %+v", pvcPath, sc.VolumeMounts)
		}

		// The function keeps its PVC; only the cert Secret is withheld.
		uc := containerByName(dep, "user-container")
		if uc == nil {
			t.Fatal("user-container not found")
		}
		ucMounts := mountPaths(uc)
		if !ucMounts[pvcPath] {
			t.Errorf("user-container should still mount the PVC at %q; got %+v", pvcPath, uc.VolumeMounts)
		}
		if ucMounts[certPath] {
			t.Errorf("user-container must not receive the Kafka cert secret at %q, got %+v", certPath, uc.VolumeMounts)
		}
	})
}

// generateDeployment narrows scale.min (int64) to the Deployment's int32
// replica count. Function.Validate rejects out-of-range values, but Deploy is
// reachable without it, so generateDeployment guards the narrowing itself:
// negative values (which would otherwise be silently normalized to one replica)
// and values above int32 (which would wrap) are rejected, while valid values
// map straight through.
func Test_generateDeployment_ScaleMinBounds(t *testing.T) {
	d := &Deployer{}
	overflow := int64(math.MaxInt32) + 1
	negative := int64(-1)
	valid := int64(3)

	newFunc := func(min *int64) fn.Function {
		return fn.Function{
			Name:   "test-func",
			Deploy: fn.DeploySpec{Image: "registry.example.com/test:latest"},
			Scale:  &fn.ScaleOptions{Min: min},
		}
	}
	gen := func(f fn.Function) (*appsv1.Deployment, error) {
		rs, rcm, rpvc := sets.New[string](), sets.New[string](), sets.New[string]()
		labels, anns := testMeta(t, f)
		return d.generateDeployment(f, "default", labels, anns, &rs, &rcm, &rpvc)
	}

	for _, tt := range []struct {
		name string
		min  *int64
	}{
		{"overflow", &overflow},
		{"negative", &negative},
	} {
		t.Run(tt.name+" rejected", func(t *testing.T) {
			if _, err := gen(newFunc(tt.min)); err == nil ||
				!strings.Contains(err.Error(), "scale.min") ||
				!strings.Contains(err.Error(), "out of range") {
				t.Fatalf("expected out-of-range scale.min error, got %v", err)
			}
		})
	}

	t.Run("valid min sets replicas", func(t *testing.T) {
		deployment, err := gen(newFunc(&valid))
		if err != nil {
			t.Fatal(err)
		}
		if deployment.Spec.Replicas == nil || *deployment.Spec.Replicas != 3 {
			t.Fatalf("expected 3 replicas, got %v", deployment.Spec.Replicas)
		}
	})

	t.Run("min zero defaults to one replica", func(t *testing.T) {
		zero := int64(0)
		deployment, err := gen(newFunc(&zero))
		if err != nil {
			t.Fatal(err)
		}
		if deployment.Spec.Replicas == nil || *deployment.Spec.Replicas != 1 {
			t.Fatalf("expected 1 replica for min=0, got %v", deployment.Spec.Replicas)
		}
	})
}

// Tests for generateTriggerName

func TestGenerateTriggerName_Deterministic(t *testing.T) {
	functionName := "order-processor"
	broker := "default"
	filters := map[string]string{
		"type":   "order.created",
		"source": "api",
	}

	// Call multiple times with same input
	name1 := generateTriggerName(functionName, broker, filters)
	name2 := generateTriggerName(functionName, broker, filters)
	name3 := generateTriggerName(functionName, broker, filters)

	// Should always produce the same result
	if name1 != name2 || name2 != name3 || name1 != name3 {
		t.Errorf("generateTriggerName() is not deterministic: got %v, %v, %v", name1, name2, name3)
	}
}

func TestGenerateTriggerName_FilterOrderIndependent(t *testing.T) {
	functionName := "order-processor"
	broker := "default"

	// Same filters, different order
	filters1 := map[string]string{
		"type":   "order.created",
		"status": "pending",
		"source": "api",
	}

	filters2 := map[string]string{
		"source": "api",
		"type":   "order.created",
		"status": "pending",
	}

	filters3 := map[string]string{
		"status": "pending",
		"source": "api",
		"type":   "order.created",
	}

	name1 := generateTriggerName(functionName, broker, filters1)
	name2 := generateTriggerName(functionName, broker, filters2)
	name3 := generateTriggerName(functionName, broker, filters3)

	// Should produce the same hash regardless of map iteration order
	if name1 != name2 || name2 != name3 || name1 != name3 {
		t.Errorf("generateTriggerName() is sensitive to filter order: got %v, %v, %v", name1, name2, name3)
	}
}

func TestGenerateTriggerName_DifferentInputsDifferentNames(t *testing.T) {
	functionName := "order-processor"
	broker := "default"

	// Different filters should produce different names
	name1 := generateTriggerName(functionName, broker, map[string]string{"type": "order.created"})
	name2 := generateTriggerName(functionName, broker, map[string]string{"type": "order.paid"})
	name3 := generateTriggerName(functionName, broker, map[string]string{"type": "order.shipped"})

	if name1 == name2 || name2 == name3 || name1 == name3 {
		t.Errorf("generateTriggerName() produced same name for different filters: %v, %v, %v", name1, name2, name3)
	}

	// Different brokers should produce different names
	name4 := generateTriggerName(functionName, "default", map[string]string{"type": "order.created"})
	name5 := generateTriggerName(functionName, "production", map[string]string{"type": "order.created"})

	if name4 == name5 {
		t.Errorf("generateTriggerName() produced same name for different brokers: %v, %v", name4, name5)
	}

	// Different function names should produce different names
	name6 := generateTriggerName("order-processor", broker, map[string]string{"type": "order.created"})
	name7 := generateTriggerName("payment-processor", broker, map[string]string{"type": "order.created"})

	if name6 == name7 {
		t.Errorf("generateTriggerName() produced same name for different functions: %v, %v", name6, name7)
	}
}

func TestGenerateTriggerName_ValidKubernetesName(t *testing.T) {
	tests := []struct {
		name         string
		functionName string
		broker       string
		filters      map[string]string
	}{
		{
			name:         "standard case",
			functionName: "order-processor",
			broker:       "default",
			filters:      map[string]string{"type": "order.created"},
		},
		{
			name:         "long function name",
			functionName: "very-long-function-name-that-might-cause-issues",
			broker:       "default",
			filters:      map[string]string{"type": "test"},
		},
		{
			name:         "many filters",
			functionName: "test-func",
			broker:       "default",
			filters: map[string]string{
				"type":     "order.created",
				"source":   "api",
				"status":   "pending",
				"priority": "high",
			},
		},
		{
			name:         "empty filters",
			functionName: "test-func",
			broker:       "default",
			filters:      map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := generateTriggerName(tt.functionName, tt.broker, tt.filters)

			// Kubernetes name requirements:
			// - Max 253 characters
			if len(got) > 253 {
				t.Errorf("generateTriggerName() = %v, length %d exceeds Kubernetes limit of 253", got, len(got))
			}

			// Check format matches expected pattern
			if got[:len(tt.functionName)] != tt.functionName {
				t.Errorf("generateTriggerName() = %v, doesn't start with function name %s", got, tt.functionName)
			}

			// Should contain "-trigger-"
			if len(got) < len(tt.functionName)+17 {
				t.Errorf("generateTriggerName() = %v, invalid format (too short)", got)
			}
		})
	}
}

func TestGenerateTriggerName_ReorderingScenario(t *testing.T) {
	// Simulate the reordering scenario from the bug report
	functionName := "order-processor"
	broker := "default"

	// Original order
	sub1 := map[string]string{"type": "order.created"}
	sub2 := map[string]string{"type": "order.paid"}
	sub3 := map[string]string{"type": "order.shipped"}

	name1_original := generateTriggerName(functionName, broker, sub1)
	name2_original := generateTriggerName(functionName, broker, sub2)
	name3_original := generateTriggerName(functionName, broker, sub3)

	// Reordered (sub2, sub1, sub3)
	name2_reordered := generateTriggerName(functionName, broker, sub2)
	name1_reordered := generateTriggerName(functionName, broker, sub1)
	name3_reordered := generateTriggerName(functionName, broker, sub3)

	// Names should be the same regardless of subscription order
	if name1_original != name1_reordered {
		t.Errorf("Reordering changed trigger name for sub1: %v != %v", name1_original, name1_reordered)
	}
	if name2_original != name2_reordered {
		t.Errorf("Reordering changed trigger name for sub2: %v != %v", name2_original, name2_reordered)
	}
	if name3_original != name3_reordered {
		t.Errorf("Reordering changed trigger name for sub3: %v != %v", name3_original, name3_reordered)
	}
}

// TestGenerateTriggerName_TriggerNamingConsistency verifies that the naming
// follows a consistent pattern across multiple subscriptions
func TestGenerateTriggerName_TriggerNamingConsistency(t *testing.T) {
	functionName := "order-processor"

	// Simulate subscriptions from func.yaml
	subscriptions := []struct {
		source  string
		filters map[string]string
	}{
		{
			source:  "default",
			filters: map[string]string{"type": "com.example.order.created"},
		},
		{
			source:  "default",
			filters: map[string]string{"type": "com.example.order.paid"},
		},
		{
			source:  "default",
			filters: map[string]string{"type": "com.example.order.shipped"},
		},
	}

	triggerNames := make(map[string]bool)

	for _, sub := range subscriptions {
		name := generateTriggerName(functionName, sub.source, sub.filters)

		// Each trigger should have a unique name
		if triggerNames[name] {
			t.Errorf("Duplicate trigger name generated: %s", name)
		}
		triggerNames[name] = true

		// Verify name format
		if len(name) < len(functionName)+17 { // functionName + "-trigger-" + 8 hex chars
			t.Errorf("Trigger name too short: %s", name)
		}
	}

	// Verify we generated 3 unique names
	if len(triggerNames) != 3 {
		t.Errorf("Expected 3 unique trigger names, got %d", len(triggerNames))
	}
}

// TestGenerateTriggerName_EmptyFilters verifies behavior with empty filters
func TestGenerateTriggerName_EmptyFilters(t *testing.T) {
	name := generateTriggerName("test-func", "default", map[string]string{})

	// Should still generate a valid name based on broker alone
	expectedPrefix := "test-func-trigger-"
	if len(name) <= len(expectedPrefix) {
		t.Errorf("Expected name to have hash suffix, got: %s", name)
	}

	if name[:len(expectedPrefix)] != expectedPrefix {
		t.Errorf("Expected prefix %s, got: %s", expectedPrefix, name)
	}
}

// TestGenerateTriggerName_SpecialCharacters verifies handling of special chars in filters
func TestGenerateTriggerName_SpecialCharacters(t *testing.T) {
	// Filters with special characters
	filters := map[string]string{
		"type":   "com.example.order/created",
		"source": "https://api.example.com",
	}

	name := generateTriggerName("test-func", "default", filters)

	// Name should be valid despite special chars in filters
	expectedPrefix := "test-func-trigger-"
	if name[:len(expectedPrefix)] != expectedPrefix {
		t.Errorf("Expected prefix %s, got: %s", expectedPrefix, name)
	}

	// Hash should be 8 hex characters
	hash := name[len(expectedPrefix):]
	if len(hash) != 8 {
		t.Errorf("Expected 8-char hash, got %d chars: %s", len(hash), hash)
	}
}

// TestGenerateTriggerName_DifferentBrokers verifies different brokers produce different names
func TestGenerateTriggerName_DifferentBrokers(t *testing.T) {
	filters := map[string]string{"type": "test.event"}

	name1 := generateTriggerName("test-func", "default", filters)
	name2 := generateTriggerName("test-func", "production", filters)
	name3 := generateTriggerName("test-func", "staging", filters)

	if name1 == name2 || name2 == name3 || name1 == name3 {
		t.Errorf("Different brokers should produce different names: %s, %s, %s", name1, name2, name3)
	}
}

func TestAppendKafkaEnvs_Nil(t *testing.T) {
	base := []corev1.EnvVar{
		{Name: "EXISTING", Value: "value"},
	}
	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	got, err := AppendKafkaEnvs(base, nil, &secrets, &configMaps)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 env var, got %d", len(got))
	}
	if got[0].Name != "EXISTING" || got[0].Value != "value" {
		t.Errorf("expected existing env var unchanged, got %v", got[0])
	}
}

func TestAppendKafkaEnvs_AllFields(t *testing.T) {
	base := []corev1.EnvVar{
		{Name: "EXISTING", Value: "value"},
	}
	kafka := &fn.KafkaConfig{
		Brokers:       "broker1:9092,broker2:9092",
		Topic:         "my-topic",
		ConsumerGroup: "my-group",
	}
	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	got, err := AppendKafkaEnvs(base, kafka, &secrets, &configMaps)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("expected 4 env vars (1 existing + 3 kafka), got %d", len(got))
	}
	expected := map[string]string{
		"KAFKA_BROKERS":        "broker1:9092,broker2:9092",
		"KAFKA_TOPIC":          "my-topic",
		"KAFKA_CONSUMER_GROUP": "my-group",
	}
	for _, ev := range got[1:] {
		want, ok := expected[ev.Name]
		if !ok {
			t.Errorf("unexpected env var: %s", ev.Name)
			continue
		}
		if ev.Value != want {
			t.Errorf("env var %s: expected %q, got %q", ev.Name, want, ev.Value)
		}
	}
}

// deliveryRetryPtr returns a pointer to a delivery retry count so a test can
// express an explicit value (including 0) distinctly from an omitted field.
func deliveryRetryPtr(n int) *int { return &n }

// envValue returns the value of the named env var and whether it was present.
func envValue(envs []corev1.EnvVar, name string) (string, bool) {
	for _, e := range envs {
		if e.Name == name {
			return e.Value, true
		}
	}
	return "", false
}

// TestKafkaSidecarContainer_DeliveryEnv verifies the delivery block reaches the
// sidecar container the deployer builds -- i.e. kafkaSidecarContainer wires
// AppendKafkaDeliveryEnvs through, not just that the helper works in isolation.
func TestKafkaSidecarContainer_DeliveryEnv(t *testing.T) {
	f := fn.Function{
		Name: "fn",
		Run: fn.RunSpec{
			Kafka: &fn.KafkaConfig{
				Brokers: "b:9092", Topic: "t", ConsumerGroup: "g",
				Delivery: &fn.DeliverySpec{Retry: deliveryRetryPtr(2), BackoffPolicy: "exponential"},
			},
		},
	}
	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	c, err := kafkaSidecarContainer(f, nil, &secrets, &configMaps)
	if err != nil {
		t.Fatal(err)
	}
	if c == nil {
		t.Fatal("expected a sidecar container, got nil")
	}
	if v, ok := envValue(c.Env, "FUNCTION_DELIVERY_RETRY"); !ok || v != "2" {
		t.Errorf("sidecar FUNCTION_DELIVERY_RETRY: got (%q, present=%v), want %q", v, ok, "2")
	}
	if v, ok := envValue(c.Env, "FUNCTION_DELIVERY_BACKOFF_POLICY"); !ok || v != "exponential" {
		t.Errorf("sidecar FUNCTION_DELIVERY_BACKOFF_POLICY: got (%q, present=%v), want %q", v, ok, "exponential")
	}
}

// TestKafkaSidecarContainer_RejectsInvalidDelivery verifies the sidecar build
// enforces delivery validation itself, as a backstop for deployer paths that do
// not run a preflight. The raw k8s Deployer.Deploy/Client.Deploy paths never
// call Function.Validate, so without this check a direct raw deploy with a
// malformed value (e.g. backoffDelay "soon") would bake it into a Deployment env
// var and crash-loop the adapter at startup. kafkaSidecarContainer is the single
// chokepoint every deployer builds the sidecar through, so the check belongs here.
func TestKafkaSidecarContainer_RejectsInvalidDelivery(t *testing.T) {
	f := fn.Function{
		Name: "fn",
		Run: fn.RunSpec{
			Kafka: &fn.KafkaConfig{
				Brokers: "b:9092", Topic: "t", ConsumerGroup: "g",
				Delivery: &fn.DeliverySpec{BackoffDelay: "soon"},
			},
		},
	}
	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	c, err := kafkaSidecarContainer(f, nil, &secrets, &configMaps)
	if err == nil {
		t.Fatal("expected an error for an invalid run.kafka.delivery, got nil")
	}
	if c != nil {
		t.Error("expected no container when delivery is invalid")
	}
	if !strings.Contains(err.Error(), "run.kafka.delivery.backoffDelay") {
		t.Errorf("error %q does not mention the offending field", err.Error())
	}
}

func TestAppendKafkaDeliveryEnvs_Nil(t *testing.T) {
	base := []corev1.EnvVar{{Name: "EXISTING", Value: "value"}}

	// nil kafka and a kafka with no delivery block both append nothing.
	for _, kafka := range []*fn.KafkaConfig{nil, {Brokers: "b:9092", Topic: "t", ConsumerGroup: "g"}} {
		got := AppendKafkaDeliveryEnvs(base, kafka)
		if len(got) != 1 || got[0].Name != "EXISTING" {
			t.Errorf("expected only the existing env var for kafka %+v, got %v", kafka, got)
		}
	}
}

func TestAppendKafkaDeliveryEnvs_AllFields(t *testing.T) {
	kafka := &fn.KafkaConfig{
		Brokers: "b:9092", Topic: "t", ConsumerGroup: "g",
		Delivery: &fn.DeliverySpec{
			Retry:           deliveryRetryPtr(3),
			BackoffPolicy:   "linear",
			BackoffDelay:    "200ms",
			BackoffMaxDelay: "10s",
			Timeout:         "15s",
		},
	}
	got := AppendKafkaDeliveryEnvs(nil, kafka)

	expected := map[string]string{
		"FUNCTION_DELIVERY_RETRY":             "3",
		"FUNCTION_DELIVERY_BACKOFF_POLICY":    "linear",
		"FUNCTION_DELIVERY_BACKOFF_DELAY":     "200ms",
		"FUNCTION_DELIVERY_BACKOFF_MAX_DELAY": "10s",
		// timeout maps to the runtime's existing per-attempt timeout knob.
		"FUNCTION_REQUEST_TIMEOUT": "15s",
	}
	if len(got) != len(expected) {
		t.Fatalf("expected %d env vars, got %d (%v)", len(expected), len(got), got)
	}
	for name, want := range expected {
		if v, ok := envValue(got, name); !ok || v != want {
			t.Errorf("env %s: got (%q, present=%v), want %q", name, v, ok, want)
		}
	}
}

// retry: 0 must be injected (explicit single attempt), not dropped like an unset
// field -- that is the whole point of the pointer.
func TestAppendKafkaDeliveryEnvs_RetryZeroInjected(t *testing.T) {
	kafka := &fn.KafkaConfig{
		Brokers: "b:9092", Topic: "t", ConsumerGroup: "g",
		Delivery: &fn.DeliverySpec{Retry: deliveryRetryPtr(0)},
	}
	got := AppendKafkaDeliveryEnvs(nil, kafka)
	if v, ok := envValue(got, "FUNCTION_DELIVERY_RETRY"); !ok || v != "0" {
		t.Errorf("FUNCTION_DELIVERY_RETRY: got (%q, present=%v), want %q", v, ok, "0")
	}
}

// An empty delivery block injects nothing: every unset field falls back to the
// runtime default rather than being pinned here.
func TestAppendKafkaDeliveryEnvs_OmitsUnsetFields(t *testing.T) {
	kafka := &fn.KafkaConfig{
		Brokers: "b:9092", Topic: "t", ConsumerGroup: "g",
		Delivery: &fn.DeliverySpec{},
	}
	if got := AppendKafkaDeliveryEnvs(nil, kafka); len(got) != 0 {
		t.Errorf("expected no env vars for an empty delivery block, got %v", got)
	}
}

// kafkaRuntimeContractEnvNames is the complete set of environment variable
// names func emits onto the Kafka runtime sidecar for a fully-configured
// run.kafka (delivery target + connection + security + delivery tuning). It is
// the func side of the func<->func-adapter-kafka env-var contract: the adapter
// reads exactly these names, so a rename or drop on either side turns the
// corresponding setting into a no-op at runtime.
//
// This is a func-side tripwire, not a cross-repo check. The test below compares
// func's emitted names against this local list only -- it does NOT compare them
// against the adapter. The adapter repo keeps its own independent copy of this
// list with a matching assertion (knative-extensions/func-adapter-kafka#34);
// nothing automatically reconciles the two. They are kept in lockstep by humans,
// and the failure messages below name the adapter so that a rename on one side
// is a prompt to update the other. (For real runtime enforcement the comparison
// would have to be against the adapter pinned at DefaultKafkaRuntimeImage, not
// adapter main. The integration job that runs the real image exercises only the
// ~9 connection/SASL/CA names it configures -- it sets no Delivery, client
// cert/key, or skip-verify -- so those 8 names have no automated cross-repo check
// today.)
//
// Most of these names are also pinned individually by the per-value AppendKafka*
// tests in this package, so a rename of one already fails some unit test. What
// this list adds: it enumerates the whole contract in one place, detects extra and
// duplicate names, and carries a failure message pointing at the adapter. It is
// also, as of today, the main coverage for the client-cert/key and skip-verify TLS
// names.
var kafkaRuntimeContractEnvNames = []string{
	// Delivery target (fixed value, not derived from config).
	"FUNCTION_TARGET",
	// Connection + security (AppendKafkaEnvs).
	"KAFKA_BROKERS",
	"KAFKA_TOPIC",
	"KAFKA_CONSUMER_GROUP",
	"KAFKA_SECURITY_PROTOCOL",
	"KAFKA_TLS_CA_CERT",
	"KAFKA_TLS_CLIENT_CERT",
	"KAFKA_TLS_CLIENT_KEY",
	"KAFKA_TLS_SKIP_VERIFY",
	"KAFKA_SASL_MECHANISM",
	"KAFKA_SASL_USER",
	"KAFKA_SASL_PASSWORD",
	// Delivery tuning (AppendKafkaDeliveryEnvs).
	"FUNCTION_DELIVERY_RETRY",
	"FUNCTION_DELIVERY_BACKOFF_POLICY",
	"FUNCTION_DELIVERY_BACKOFF_DELAY",
	"FUNCTION_DELIVERY_BACKOFF_MAX_DELAY",
	"FUNCTION_REQUEST_TIMEOUT",
}

// TestKafkaSidecarContainer_EnvNameContract pins the exact set of env-var names
// func emits onto the Kafka runtime sidecar for a fully-populated run.kafka.
// kafkaSidecarContainer is the single chokepoint every deployer builds the
// sidecar through, so its emitted env names ARE func's side of the contract
// surface. Asserting the set exactly -- missing, extra, or duplicated names all
// fail -- means a func-side rename fails here instead of silently neutralizing a
// setting in production. This guards only the func side; see
// kafkaRuntimeContractEnvNames for why there is no automated cross-repo check
// and how the adapter mirror (adapter#34) keeps the two lists aligned by hand.
func TestKafkaSidecarContainer_EnvNameContract(t *testing.T) {
	f := fn.Function{
		Name: "fn",
		Run: fn.RunSpec{
			Kafka: &fn.KafkaConfig{
				Brokers:          "b:9092",
				Topic:            "t",
				ConsumerGroup:    "g",
				SecurityProtocol: "SASL_SSL",
				TLS: &fn.KafkaTLS{
					CACert:     "/etc/kafka/ca/ca.crt",
					ClientCert: "/etc/kafka/client/tls.crt",
					ClientKey:  "/etc/kafka/client/tls.key",
					SkipVerify: true,
				},
				SASL: &fn.KafkaSASL{
					Mechanism: "SCRAM-SHA-512",
					User:      "alice",
					Password:  "s3cret",
				},
				Delivery: &fn.DeliverySpec{
					Retry:           deliveryRetryPtr(3),
					BackoffPolicy:   "exponential",
					BackoffDelay:    "100ms",
					BackoffMaxDelay: "30s",
					Timeout:         "30s",
				},
			},
		},
	}
	// The "extra names" assertion below only catches a new env var if the
	// fixture actually exercises the config branch that emits it. A newly added
	// run.kafka field whose env var the fixture leaves unset would slip through.
	// Guard against that: fail if any fixture field is zero-valued, so adding a
	// field to KafkaConfig (or a nested struct) forces it to be populated here,
	// which in turn brings its env name into the contract assertion.
	//
	// This guard only covers new *fields*. It cannot catch an env var emitted only
	// for a particular *value* of an existing field -- e.g. one gated on
	// SecurityProtocol == "SSL" when the fixture sets "SASL_SSL". A single fixture
	// cannot exercise every such branch; those names need their own per-value test.
	assertNoZeroFields(t, reflect.ValueOf(f.Run.Kafka), "run.kafka")

	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	c, err := kafkaSidecarContainer(f, nil, &secrets, &configMaps)
	if err != nil {
		t.Fatalf("kafkaSidecarContainer: %v", err)
	}
	if c == nil {
		t.Fatal("expected a sidecar container, got nil")
	}

	// A duplicate name would be lost in the set comparison below, so catch it first
	// and report the offending name(s), not the whole distinct set.
	got := sets.New[string]()
	var duplicates []string
	for _, e := range c.Env {
		if got.Has(e.Name) {
			duplicates = append(duplicates, e.Name)
		}
		got.Insert(e.Name)
	}
	if len(duplicates) > 0 {
		t.Errorf("sidecar emits duplicate env var name(s) %v (%d env vars, %d distinct names)",
			duplicates, len(c.Env), got.Len())
	}

	want := sets.New(kafkaRuntimeContractEnvNames...)
	if missing := want.Difference(got); missing.Len() > 0 {
		t.Errorf("sidecar is missing contract env vars %v; if an env var was intentionally renamed or removed, update kafkaRuntimeContractEnvNames AND the adapter's read side together",
			sets.List(missing))
	}
	if extra := got.Difference(want); extra.Len() > 0 {
		t.Errorf("sidecar emits env vars outside the contract list %v; add them to kafkaRuntimeContractEnvNames AND the adapter's read side, or drop them",
			sets.List(extra))
	}
}

// assertNoZeroFields fails if any field reachable from v is left at its zero
// value, recursing through pointers and nested structs. It keeps the env-name
// contract fixture exhaustive: a new run.kafka field forces a fixture update
// here (and thus a contract entry) instead of silently escaping the "extra
// names" check because its env var was never emitted.
func assertNoZeroFields(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			t.Errorf("fixture field %s is nil; populate every run.kafka field so the env-name contract covers it", path)
			return
		}
		assertNoZeroFields(t, v.Elem(), path)
	case reflect.Struct:
		tp := v.Type()
		for i := 0; i < v.NumField(); i++ {
			assertNoZeroFields(t, v.Field(i), path+"."+tp.Field(i).Name)
		}
	default:
		if v.IsZero() {
			t.Errorf("fixture field %s is zero-valued; populate every run.kafka field so the env-name contract covers it", path)
		}
	}
}

func TestAppendKafkaEnvs_MissingBrokers(t *testing.T) {
	base := []corev1.EnvVar{
		{Name: "EXISTING", Value: "value"},
	}
	kafka := &fn.KafkaConfig{
		Brokers:       "",
		Topic:         "my-topic",
		ConsumerGroup: "my-group",
	}
	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	got, err := AppendKafkaEnvs(base, kafka, &secrets, &configMaps)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 env var (unchanged), got %d", len(got))
	}
}

func TestAppendKafkaEnvs_MissingTopic(t *testing.T) {
	base := []corev1.EnvVar{
		{Name: "EXISTING", Value: "value"},
	}
	kafka := &fn.KafkaConfig{
		Brokers:       "broker1:9092",
		Topic:         "",
		ConsumerGroup: "my-group",
	}
	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	got, err := AppendKafkaEnvs(base, kafka, &secrets, &configMaps)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 env var (unchanged), got %d", len(got))
	}
}

func TestAppendKafkaEnvs_SASL_SSL(t *testing.T) {
	kafka := &fn.KafkaConfig{
		Brokers:          "broker:9093",
		Topic:            "my-topic",
		ConsumerGroup:    "my-group",
		SecurityProtocol: "SASL_SSL",
		TLS:              &fn.KafkaTLS{CACert: "/etc/kafka/ca/ca.crt"},
		SASL:             &fn.KafkaSASL{Mechanism: "SCRAM-SHA-512", User: "alice", Password: "s3cret"},
	}
	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	got, err := AppendKafkaEnvs(nil, kafka, &secrets, &configMaps)
	if err != nil {
		t.Fatal(err)
	}
	envMap := make(map[string]string)
	for _, ev := range got {
		envMap[ev.Name] = ev.Value
	}
	if envMap["KAFKA_SECURITY_PROTOCOL"] != "SASL_SSL" {
		t.Errorf("KAFKA_SECURITY_PROTOCOL = %q", envMap["KAFKA_SECURITY_PROTOCOL"])
	}
	if envMap["KAFKA_TLS_CA_CERT"] != "/etc/kafka/ca/ca.crt" {
		t.Errorf("KAFKA_TLS_CA_CERT = %q", envMap["KAFKA_TLS_CA_CERT"])
	}
	if envMap["KAFKA_SASL_MECHANISM"] != "SCRAM-SHA-512" {
		t.Errorf("KAFKA_SASL_MECHANISM = %q", envMap["KAFKA_SASL_MECHANISM"])
	}
	if envMap["KAFKA_SASL_USER"] != "alice" {
		t.Errorf("KAFKA_SASL_USER = %q", envMap["KAFKA_SASL_USER"])
	}
	if envMap["KAFKA_SASL_PASSWORD"] != "s3cret" {
		t.Errorf("KAFKA_SASL_PASSWORD = %q", envMap["KAFKA_SASL_PASSWORD"])
	}
}

func TestAppendKafkaEnvs_SecretRef(t *testing.T) {
	kafka := &fn.KafkaConfig{
		Brokers:          "broker:9093",
		Topic:            "my-topic",
		ConsumerGroup:    "my-group",
		SecurityProtocol: "SASL_SSL",
		SASL: &fn.KafkaSASL{
			Mechanism: "PLAIN",
			User:      "{{ secret:my-kafka-user:username }}",
			Password:  "{{ secret:my-kafka-user:password }}",
		},
	}
	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	got, err := AppendKafkaEnvs(nil, kafka, &secrets, &configMaps)
	if err != nil {
		t.Fatal(err)
	}

	envByName := make(map[string]corev1.EnvVar, len(got))
	for _, ev := range got {
		envByName[ev.Name] = ev
	}

	userEnv, ok := envByName["KAFKA_SASL_USER"]
	if !ok {
		t.Fatal("KAFKA_SASL_USER not found in env vars")
	}
	if userEnv.ValueFrom == nil || userEnv.ValueFrom.SecretKeyRef == nil {
		t.Fatal("KAFKA_SASL_USER should have ValueFrom with SecretKeyRef")
	}
	if userEnv.ValueFrom.SecretKeyRef.Name != "my-kafka-user" {
		t.Errorf("secret name = %q, want my-kafka-user", userEnv.ValueFrom.SecretKeyRef.Name)
	}
	if userEnv.ValueFrom.SecretKeyRef.Key != "username" {
		t.Errorf("secret key = %q, want username", userEnv.ValueFrom.SecretKeyRef.Key)
	}

	passEnv, ok := envByName["KAFKA_SASL_PASSWORD"]
	if !ok {
		t.Fatal("KAFKA_SASL_PASSWORD not found in env vars")
	}
	if passEnv.ValueFrom == nil || passEnv.ValueFrom.SecretKeyRef == nil {
		t.Fatal("KAFKA_SASL_PASSWORD should have ValueFrom with SecretKeyRef")
	}
	if passEnv.ValueFrom.SecretKeyRef.Key != "password" {
		t.Errorf("secret key = %q, want password", passEnv.ValueFrom.SecretKeyRef.Key)
	}
	if !secrets.Has("my-kafka-user") {
		t.Error("secret my-kafka-user should be tracked in referencedSecrets")
	}
}

func TestAppendKafkaEnvs_LocalEnvRef(t *testing.T) {
	t.Setenv("FUNC_TEST_KAFKA_SASL_USER", "local-user")
	t.Setenv("FUNC_TEST_KAFKA_SASL_PASSWORD", "local password")
	kafka := &fn.KafkaConfig{
		Brokers:          "broker:9093",
		Topic:            "my-topic",
		ConsumerGroup:    "my-group",
		SecurityProtocol: "SASL_SSL",
		SASL: &fn.KafkaSASL{
			Mechanism: "PLAIN",
			User:      "{{ env:FUNC_TEST_KAFKA_SASL_USER }}",
			Password:  "{{ env:FUNC_TEST_KAFKA_SASL_PASSWORD }}",
		},
	}
	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	got, err := AppendKafkaEnvs(nil, kafka, &secrets, &configMaps)
	if err != nil {
		t.Fatal(err)
	}
	envByName := make(map[string]corev1.EnvVar, len(got))
	for _, ev := range got {
		envByName[ev.Name] = ev
	}
	for name, want := range map[string]string{
		"KAFKA_SASL_USER":     "local-user",
		"KAFKA_SASL_PASSWORD": "local password",
	} {
		got, ok := envByName[name]
		if !ok || got.Value != want || got.ValueFrom != nil {
			t.Errorf("%s = %+v, want literal value %q", name, got, want)
		}
	}
	if secrets.Len() != 0 || configMaps.Len() != 0 {
		t.Errorf("local env references added cluster resources: secrets=%v configMaps=%v", secrets, configMaps)
	}
}

func TestAppendKafkaEnvs_UnsetLocalEnvRef(t *testing.T) {
	const name = "FUNC_TEST_KAFKA_SASL_USER_UNSET"
	previous, wasSet := os.LookupEnv(name)
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if wasSet {
			_ = os.Setenv(name, previous)
		} else {
			_ = os.Unsetenv(name)
		}
	})

	kafka := &fn.KafkaConfig{
		Brokers:          "broker:9093",
		Topic:            "my-topic",
		ConsumerGroup:    "my-group",
		SecurityProtocol: "SASL_SSL",
		SASL:             &fn.KafkaSASL{User: "{{ env:" + name + " }}", Password: "p"},
	}
	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	_, err := AppendKafkaEnvs(nil, kafka, &secrets, &configMaps)
	if err == nil || !strings.Contains(err.Error(), "run.kafka.sasl.user") || !strings.Contains(err.Error(), name) {
		t.Fatalf("AppendKafkaEnvs() error = %v, want unset variable %s to be named", err, name)
	}
}

func TestAppendKafkaEnvs_MalformedSecretRef(t *testing.T) {
	kafka := &fn.KafkaConfig{
		Brokers:          "broker:9093",
		Topic:            "my-topic",
		ConsumerGroup:    "my-group",
		SecurityProtocol: "SASL_SSL",
		SASL: &fn.KafkaSASL{
			Mechanism: "PLAIN",
			User:      "{{ secret:my-user:name }}trailing",
			Password:  "p",
		},
	}
	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	_, err := AppendKafkaEnvs(nil, kafka, &secrets, &configMaps)
	if err == nil {
		t.Fatal("expected error for malformed secret reference with trailing content")
	}
}

func TestAppendKafkaEnvs_MalformedSecretRefTrailingBraces(t *testing.T) {
	kafka := &fn.KafkaConfig{
		Brokers:          "broker:9093",
		Topic:            "my-topic",
		ConsumerGroup:    "my-group",
		SecurityProtocol: "SASL_SSL",
		SASL: &fn.KafkaSASL{
			Mechanism: "PLAIN",
			User:      "u",
			Password:  "{{ secret:s:k }}junk}}",
		},
	}
	secrets := sets.New[string]()
	configMaps := sets.New[string]()
	_, err := AppendKafkaEnvs(nil, kafka, &secrets, &configMaps)
	if err == nil {
		t.Fatal("expected error for malformed secret reference with trailing braces")
	}
}

func Test_ProcessVolumes_NilPath(t *testing.T) {
	secretName := "my-secret"
	referencedSecrets := sets.New[string]()
	referencedConfigMaps := sets.New[string]()
	referencedPVCs := sets.New[string]()

	volumes := []fn.Volume{
		{Secret: &secretName, Path: nil},
	}

	_, _, err := ProcessVolumes(volumes, &referencedSecrets, &referencedConfigMaps, &referencedPVCs)
	if err == nil {
		t.Fatal("expected error for volume with nil path, got nil")
	}
	if !strings.Contains(err.Error(), "missing required path") {
		t.Fatalf("unexpected error message: %s", err.Error())
	}
}

func Test_ProcessVolumes_NilPathConfigMap(t *testing.T) {
	configMapName := "my-config"
	referencedSecrets := sets.New[string]()
	referencedConfigMaps := sets.New[string]()
	referencedPVCs := sets.New[string]()

	volumes := []fn.Volume{
		{ConfigMap: &configMapName, Path: nil},
	}

	_, _, err := ProcessVolumes(volumes, &referencedSecrets, &referencedConfigMaps, &referencedPVCs)
	if err == nil {
		t.Fatal("expected error for volume with nil path, got nil")
	}
	if !strings.Contains(err.Error(), "missing required path") {
		t.Fatalf("unexpected error message: %s", err.Error())
	}
}

func Test_ProcessVolumes_ValidPath(t *testing.T) {
	secretName := "my-secret"
	path := "/etc/secret"
	referencedSecrets := sets.New[string]()
	referencedConfigMaps := sets.New[string]()
	referencedPVCs := sets.New[string]()

	volumes := []fn.Volume{
		{Secret: &secretName, Path: &path},
	}

	vols, mounts, err := ProcessVolumes(volumes, &referencedSecrets, &referencedConfigMaps, &referencedPVCs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(vols) != 1 {
		t.Fatalf("expected 1 volume, got %d", len(vols))
	}
	if len(mounts) != 1 {
		t.Fatalf("expected 1 mount, got %d", len(mounts))
	}
	if mounts[0].MountPath != "/etc/secret" {
		t.Errorf("expected mount path /etc/secret, got %s", mounts[0].MountPath)
	}
}

// Test_ResolveExposure_NoExposer: a Deployer with no Exposer performs no
// exposure at all. Every valid intent, active or not, leaves the function
// cluster-local and reports applying nothing; only an unrecognized value is
// an error, since that cannot be applied or torn down by anyone. This is the
// state keda's embedded raw Deployer runs in on every deploy, so it must stay
// quiet - keda exposes its own Route afterwards (pkg/keda/exposure.go).
func Test_ResolveExposure_NoExposer(t *testing.T) {
	d := NewDeployer()
	f := fn.Function{Name: "f", Deploy: fn.DeploySpec{Namespace: "ns"}}
	ctx := t.Context()
	clientset := fake.NewClientset()
	dynClient := dynamicfakeclient.NewSimpleDynamicClient(runtime.NewScheme())

	tests := []struct {
		name   string
		expose string
	}{
		{name: "empty: cluster-local", expose: ""},
		{name: "none: cluster-local", expose: "none"},
		{name: "route without exposer: cluster-local, no error", expose: "route"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f.Expose = tt.expose
			url, applied, err := d.resolveExposure(ctx, f, "ns", testService(nil), clientset, dynClient, nil, nil)
			if err != nil {
				t.Fatalf("resolveExposure(%q): unexpected error: %v", tt.expose, err)
			}
			if applied != "" {
				t.Errorf("resolveExposure(%q): applied = %q, want empty", tt.expose, applied)
			}
			if url == "" {
				t.Errorf("resolveExposure(%q): expected a non-empty cluster-local URL", tt.expose)
			}
		})
	}
}

// stubExposer stands in for a real exposure mechanism, recording what it was
// asked to do so a test can assert on it without a cluster.
type stubExposer struct {
	host        string
	unexposeErr error
	exposed     []deployer.Exposure
	unexposed   []string
}

func (s *stubExposer) Expose(_ context.Context, _ dynamic.Interface, e deployer.Exposure) (string, error) {
	s.exposed = append(s.exposed, e)
	return s.host, nil
}

func (s *stubExposer) Unexpose(_ context.Context, _ dynamic.Interface, ref deployer.ExposureRef) error {
	s.unexposed = append(s.unexposed, ref.Namespace+"/"+ref.FunctionNamespace+"/"+ref.FunctionName)
	return s.unexposeErr
}

func testService(annotations map[string]string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name: "f", Namespace: "ns", Annotations: annotations,
		},
	}
}

// Test_ResolveExposure_NoExposerLeavesHostnameAlone: a Deployer with no
// Exposer must leave the exposure record untouched, cluster-local intent
// included. Keda's embedded raw Deployer runs in exactly this state on every
// keda deploy, while keda's own exposing object and the record keda wrote
// for it are in place; clearing it here would blank the hostname Describe
// and List read back and lose the Route's location teardown reads.
func Test_ResolveExposure_NoExposerLeavesHostnameAlone(t *testing.T) {
	const (
		host    = "f-ns.apps.example.com"
		routeNS = "openshift-keda"
	)
	ctx := t.Context()
	svc := testService(map[string]string{
		RouteHostnameAnnotation:  host,
		RouteNamespaceAnnotation: routeNS,
	})
	clientset := fake.NewClientset(svc)
	dynClient := dynamicfakeclient.NewSimpleDynamicClient(runtime.NewScheme())

	d := NewDeployer()
	f := fn.Function{Name: "f", Expose: fn.ExposeNone, Deploy: fn.DeploySpec{Namespace: "ns"}}

	if _, applied, err := d.resolveExposure(ctx, f, "ns", svc, clientset, dynClient, nil, nil); err != nil {
		t.Fatal(err)
	} else if applied != "" {
		t.Errorf("applied = %q, want empty", applied)
	}

	svc, err := clientset.CoreV1().Services("ns").Get(ctx, "f", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := svc.Annotations[RouteHostnameAnnotation]; got != host {
		t.Errorf("expected hostname %q to survive, got %q", host, got)
	}
	if got := svc.Annotations[RouteNamespaceAnnotation]; got != routeNS {
		t.Errorf("expected route namespace %q to survive, got %q", routeNS, got)
	}
}

// Test_generateService_CarriesExposureRecordAcrossRedeploy pins that a
// redeploy does not erase the exposure record.
//
// Every other annotation here is regenerated from func.yaml, and the update
// replaces the Service's whole annotation map, so anything cluster-derived
// survives only by being copied off the live Service. The record is
// cluster-derived: the hostname is the one the router admitted, whether
// minted by it or given with --domain, and the exposing step chooses the
// namespace for Route. Both are known only after this write.
//
// The hostname is what Describe and List report; the location is what keda's
// delete and its unexpose toggle use to find the Route. Carrying only the
// hostname would leave a function advertising a URL whose Route has no
// recorded home, putting the delete back to guessing at a namespace.
func Test_generateService_CarriesExposureRecordAcrossRedeploy(t *testing.T) {
	const (
		host    = "f-ns.apps.example.com"
		routeNS = "openshift-keda"
	)
	d := NewDeployer()
	// A function already deployed to "ns". Each subtest regenerates its
	// Service as a redeploy would, against a different live Service.
	f := fn.Function{Name: "f", Deploy: fn.DeploySpec{Namespace: "ns"}}
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "f", Namespace: "ns"}}

	generate := func(t *testing.T, existing *corev1.Service) *corev1.Service {
		t.Helper()
		labels, anns := testMeta(t, f)
		svc, err := d.generateService(f, "ns", labels, anns, deployment, existing)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}

	// An exposed function: the live Service records both the hostname and
	// where the Route is. A redeploy must keep both.
	t.Run("hostname and route namespace both survive", func(t *testing.T) {
		svc := generate(t, testService(map[string]string{
			RouteHostnameAnnotation:  host,
			RouteNamespaceAnnotation: routeNS,
		}))
		if got := svc.Annotations[RouteHostnameAnnotation]; got != host {
			t.Errorf("hostname = %q, want %q", got, host)
		}
		if got := svc.Annotations[RouteNamespaceAnnotation]; got != routeNS {
			t.Errorf("route namespace = %q, want %q", got, routeNS)
		}
	})

	t.Run("record does not leak onto the shared annotation map", func(t *testing.T) {
		labels, anns := testMeta(t, f)
		existing := testService(map[string]string{
			RouteHostnameAnnotation:  host,
			RouteNamespaceAnnotation: routeNS,
		})
		if _, err := d.generateService(f, "ns", labels, anns, deployment, existing); err != nil {
			t.Fatal(err)
		}
		if _, ok := anns[RouteHostnameAnnotation]; ok {
			t.Error("generateService must clone before writing the record; the Deployment's map must stay clean")
		}
	})

	// Never exposed: no record appears, and a create (no live Service at
	// all) is the same case. The copy is conditional on the key being
	// present, so an unexposed Service does not grow empty annotations.
	t.Run("nothing recorded leaves both off", func(t *testing.T) {
		for name, existing := range map[string]*corev1.Service{
			"live Service with no record": testService(nil),
			"create, no live Service":     nil,
		} {
			t.Run(name, func(t *testing.T) {
				svc := generate(t, existing)
				if got, ok := svc.Annotations[RouteHostnameAnnotation]; ok {
					t.Errorf("expected no hostname annotation, got %q", got)
				}
				if got, ok := svc.Annotations[RouteNamespaceAnnotation]; ok {
					t.Errorf("expected no route-namespace annotation, got %q", got)
				}
			})
		}
	})
}

// Test_ResolveExposure_WithExposer covers both directions of the reconcile a
// wired Exposer performs: active intent creates and records the hostname,
// cluster-local intent removes and clears it. The removal half is what makes
// toggling --expose=route off across redeploys work.
func Test_ResolveExposure_WithExposer(t *testing.T) {
	t.Run("active intent exposes and records the host", func(t *testing.T) {
		const host = "f-ns.apps.example.com"
		ctx := t.Context()
		// No Deployment staged: exposure must not depend on one existing.
		clientset := fake.NewClientset(testService(nil))
		dynClient := dynamicfakeclient.NewSimpleDynamicClient(runtime.NewScheme())

		exposer := &stubExposer{host: host}
		d := NewDeployer(WithExposer(exposer))
		f := fn.Function{Name: "f", Expose: fn.ExposeRoute, Deploy: fn.DeploySpec{Namespace: "ns"}}

		svc := testService(nil)
		svc.UID = "uid-svc"
		url, applied, err := d.resolveExposure(ctx, f, "ns", svc, clientset, dynClient, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if applied != fn.ExposeRoute {
			t.Errorf("applied = %q, want %q", applied, fn.ExposeRoute)
		}
		if url != "https://"+host {
			t.Errorf("url = %q, want %q", url, "https://"+host)
		}
		if len(exposer.exposed) != 1 {
			t.Fatalf("expected exactly one Expose call, got %d", len(exposer.exposed))
		}
		// The raw deployer exposes the function's own Service, which also owns
		// the Route so it never outlives its traffic target.
		e := exposer.exposed[0]
		if e.Name != "f" || e.Namespace != "ns" || e.TargetService != "f" || e.TargetPort != "http" {
			t.Errorf("unexpected Exposure target: %+v", e)
		}
		if e.Owner == nil || e.Owner.Kind != "Service" || e.Owner.Name != "f" || e.Owner.UID != "uid-svc" {
			t.Errorf("expected the Service as owner, got %+v", e.Owner)
		}

		updated, err := clientset.CoreV1().Services("ns").Get(ctx, "f", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := updated.Annotations[RouteHostnameAnnotation]; got != host {
			t.Errorf("expected hostname %q recorded on the Service, got %q", host, got)
		}
		// The record is written both-or-neither; the raw deployer's Route
		// sits in the function's own namespace.
		if got := updated.Annotations[RouteNamespaceAnnotation]; got != "ns" {
			t.Errorf("expected route namespace %q recorded on the Service, got %q", "ns", got)
		}
	})

	t.Run("cluster-local intent with a record unexposes and clears it", func(t *testing.T) {
		ctx := t.Context()
		svc := testService(map[string]string{
			RouteHostnameAnnotation:  "stale.apps.example.com",
			RouteNamespaceAnnotation: "ns",
		})
		clientset := fake.NewClientset(svc)
		dynClient := dynamicfakeclient.NewSimpleDynamicClient(runtime.NewScheme())

		exposer := &stubExposer{}
		d := NewDeployer(WithExposer(exposer))
		f := fn.Function{Name: "f", Expose: fn.ExposeNone, Deploy: fn.DeploySpec{Namespace: "ns"}}

		_, applied, err := d.resolveExposure(ctx, f, "ns", svc, clientset, dynClient, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if applied != "" {
			t.Errorf("applied = %q, want empty", applied)
		}
		// The raw deployer's Route sits beside its function, so the recorded
		// namespace and the function's namespace are the same.
		if len(exposer.unexposed) != 1 || exposer.unexposed[0] != "ns/ns/f" {
			t.Errorf("expected one Unexpose of ns/ns/f, got %v", exposer.unexposed)
		}

		updated, err := clientset.CoreV1().Services("ns").Get(ctx, "f", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := updated.Annotations[RouteHostnameAnnotation]; ok {
			t.Errorf("expected the stale hostname cleared, still %q", got)
		}
		if got, ok := updated.Annotations[RouteNamespaceAnnotation]; ok {
			t.Errorf("expected the recorded namespace cleared, still %q", got)
		}
	})
}

// Test_ResolveExposure_RecordFailureRollsBack: the Route is created before
// the record is written, and the no-record paths never look for one. A
// recording failure must therefore take the just-created Route back down;
// otherwise a live, unrecorded exposure survives that --expose=none cannot
// remove.
func Test_ResolveExposure_RecordFailureRollsBack(t *testing.T) {
	const host = "f-ns.apps.example.com"
	newClientset := func() *fake.Clientset {
		clientset := fake.NewClientset(testService(nil))
		clientset.PrependReactor("update", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, fmt.Errorf("boom")
		})
		return clientset
	}
	f := fn.Function{Name: "f", Expose: fn.ExposeRoute, Deploy: fn.DeploySpec{Namespace: "ns"}}
	dynClient := dynamicfakeclient.NewSimpleDynamicClient(runtime.NewScheme())

	t.Run("rollback happens and both facts are reported", func(t *testing.T) {
		exposer := &stubExposer{host: host}
		d := NewDeployer(WithExposer(exposer))

		_, _, err := d.resolveExposure(t.Context(), f, "ns", testService(nil), newClientset(), dynClient, nil, nil)
		if err == nil {
			t.Fatal("expected the deploy to fail when the record cannot be written")
		}
		if len(exposer.unexposed) != 1 || exposer.unexposed[0] != "ns/ns/f" {
			t.Errorf("expected exactly one rollback Unexpose of ns/ns/f, got %v", exposer.unexposed)
		}
		if !strings.Contains(err.Error(), "rolled back") {
			t.Errorf("expected the error to say the Route was rolled back, got: %v", err)
		}
	})

	t.Run("a failed rollback reports both failures", func(t *testing.T) {
		exposer := &stubExposer{host: host, unexposeErr: fmt.Errorf("also boom")}
		d := NewDeployer(WithExposer(exposer))

		_, _, err := d.resolveExposure(t.Context(), f, "ns", testService(nil), newClientset(), dynClient, nil, nil)
		if err == nil {
			t.Fatal("expected the deploy to fail")
		}
		if !strings.Contains(err.Error(), "recording the exposure failed") ||
			!strings.Contains(err.Error(), "rolling the Route back failed") {
			t.Errorf("expected both failures reported, got: %v", err)
		}
	})
}

// Test_ResolveExposure_RecordOrSilence: teardown acts on the record the Service
// carries, and on nothing else.
//
// No record means this deployer created no Route, so the Route API is not
// reached at all and the intent behind the opt-out makes no difference. A
// record means a Route was made and is owed removal, so any failure to remove
// it is fatal: reporting cluster-local while an address nothing owns keeps
// serving is the outcome this refuses.
func Test_ResolveExposure_RecordOrSilence(t *testing.T) {
	// unexposeErr on a no-record case is staged to fail loudly if reached.
	notCalled := errors.New("must not be called")
	denied := fmt.Errorf("%w: forbidden", deployer.ErrExposureNotVisible)

	tests := []struct {
		name        string
		expose      string
		record      bool
		unexposeErr error
		wantErr     bool
		wantCalls   int
	}{
		{name: "no record, unset intent: silent", expose: "", unexposeErr: notCalled},
		{name: "no record, explicit none: silent", expose: fn.ExposeNone, unexposeErr: notCalled},
		{name: "record, denied removal: fatal", expose: fn.ExposeNone, record: true,
			unexposeErr: denied, wantErr: true, wantCalls: 1},
		{name: "record, any other failure: fatal", expose: fn.ExposeNone, record: true,
			unexposeErr: errors.New("boom"), wantErr: true, wantCalls: 1},
		{name: "record, removal succeeds: proceeds", expose: fn.ExposeNone, record: true, wantCalls: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			var ann map[string]string
			if tt.record {
				ann = map[string]string{
					RouteHostnameAnnotation:  "f-ns.apps.example.com",
					RouteNamespaceAnnotation: "ns",
				}
			}
			svc := testService(ann)
			clientset := fake.NewClientset(svc)
			dynClient := dynamicfakeclient.NewSimpleDynamicClient(runtime.NewScheme())

			exposer := &stubExposer{unexposeErr: tt.unexposeErr}
			d := NewDeployer(WithExposer(exposer))
			f := fn.Function{Name: "f", Expose: tt.expose, Deploy: fn.DeploySpec{Namespace: "ns"}}

			_, applied, err := d.resolveExposure(ctx, f, "ns", svc, clientset, dynClient, nil, nil)
			switch {
			case tt.wantErr && err == nil:
				t.Fatal("expected a removal failure to be fatal where a record exists")
			case !tt.wantErr && err != nil:
				t.Fatalf("expected the deploy to proceed, got %v", err)
			case !tt.wantErr && applied != "":
				t.Errorf("applied = %q, want empty", applied)
			}
			if len(exposer.unexposed) != tt.wantCalls {
				t.Errorf("Unexpose calls = %d, want %d", len(exposer.unexposed), tt.wantCalls)
			}
		})
	}
}

// Test_DeployNamespace pins the rule two packages now share. pkg/keda checks
// the name its Route would take BEFORE the embedded raw deploy runs, so it
// needs this answer early; a copy of the rule there could drift and validate a
// name this deployer would not use.
func Test_DeployNamespace(t *testing.T) {
	tests := []struct {
		name      string
		requested string
		deployed  string
		want      string
		wantErr   bool
	}{
		{
			name: "requested wins", requested: "want-this", deployed: "already-here",
			want: "want-this",
		},
		{
			// A redeploy with no --namespace stays where it is.
			name: "falls back to where it is deployed", requested: "", deployed: "already-here",
			want: "already-here",
		},
		{
			name: "requested only", requested: "want-this", deployed: "",
			want: "want-this",
		},
		{
			// Neither known: the caller has to be told, not given a guess.
			name: "neither: an error, never a default", requested: "", deployed: "",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := fn.Function{Name: "f", Namespace: tt.requested}
			f.Deploy.Namespace = tt.deployed

			got, err := DeployNamespace(f)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got namespace %q", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("DeployNamespace() = %q, want %q", got, tt.want)
			}
		})
	}
}

// Test_DomainStaysOutOfSelectors guards that Deployment and Service
// selectors are identity-only. Deployment.spec.selector is immutable, so
// domain or user labels there make later changes require recreation. Those
// labels stay on object metadata and the pod template.
func Test_DomainStaysOutOfSelectors(t *testing.T) {
	d := NewDeployer()
	team := "red"
	teamKey := "team"
	f := fn.Function{
		Name:   "f",
		Domain: "f.example.test",
		Deploy: fn.DeploySpec{
			Image:  "registry.example.com/f:latest",
			Labels: []fn.Label{{Key: &teamKey, Value: &team}},
		},
	}
	rs, rcm, rpvc := sets.New[string](), sets.New[string](), sets.New[string]()
	labels, anns := testMeta(t, f)
	deployment, err := d.generateDeployment(f, "ns", labels, anns, &rs, &rcm, &rpvc)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := deployment.Spec.Selector.MatchLabels[deployer.DomainLabel]; ok {
		t.Error("expected the immutable Deployment selector to exclude the domain label")
	}
	if _, ok := deployment.Spec.Selector.MatchLabels["team"]; ok {
		t.Error("expected the immutable Deployment selector to exclude user labels")
	}
	if got := deployment.Spec.Template.Labels[deployer.DomainLabel]; got != f.Domain {
		t.Errorf("expected the pod template labels to carry the domain, got %q", got)
	}
	if got := deployment.Spec.Template.Labels["team"]; got != "red" {
		t.Errorf("expected the pod template labels to carry the user label, got %q", got)
	}
	if got := deployment.Labels[deployer.DomainLabel]; got != f.Domain {
		t.Errorf("expected the Deployment labels to carry the domain, got %q", got)
	}
	// The API server requires the selector to be satisfied by the template
	// labels; assert the subset relation holds after the filtering.
	for k, v := range deployment.Spec.Selector.MatchLabels {
		if deployment.Spec.Template.Labels[k] != v {
			t.Errorf("selector entry %s=%s not satisfied by template labels", k, v)
		}
	}

	svc, err := d.generateService(f, "ns", labels, anns, deployment, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.Spec.Selector[deployer.DomainLabel]; ok {
		t.Error("expected the Service selector to exclude the domain label")
	}
	if _, ok := svc.Spec.Selector["team"]; ok {
		t.Error("expected the Service selector to exclude user labels")
	}
	if got := svc.Labels[deployer.DomainLabel]; got != f.Domain {
		t.Errorf("expected the Service labels to carry the domain, got %q", got)
	}
}

// Test_generateService_OwnerReferenceOmitsBlockOwnerDeletion guards the
// hand-built owner reference. metav1.NewControllerRef would also set
// BlockOwnerDeletion. Under OpenShift's OwnerReferencesPermissionEnforcement
// admission plugin, writing that flag requires update on the owner's
// finalizers subresource; ordinary users and the pipeline ServiceAccount
// hold no such grant, so the Service create fails outright. KinD does not
// run the plugin, so CI cannot catch a regression; this test can.
func Test_generateService_OwnerReferenceOmitsBlockOwnerDeletion(t *testing.T) {
	d := NewDeployer()
	f := fn.Function{Name: "f", Deploy: fn.DeploySpec{Image: "registry.example.com/f:latest"}}
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "f", Namespace: "ns", UID: "uid-1"}}

	labels, anns := testMeta(t, f)
	svc, err := d.generateService(f, "ns", labels, anns, deployment, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(svc.OwnerReferences) != 1 {
		t.Fatalf("expected exactly 1 owner reference, got %d", len(svc.OwnerReferences))
	}
	ref := svc.OwnerReferences[0]
	if ref.Kind != "Deployment" || ref.Name != "f" || ref.UID != "uid-1" {
		t.Errorf("expected the Deployment as owner, got %+v", ref)
	}
	if ref.Controller == nil || !*ref.Controller {
		t.Error("expected Controller set on the owner reference")
	}
	if ref.BlockOwnerDeletion != nil {
		t.Error("expected BlockOwnerDeletion left unset: setting it makes OpenShift's " +
			"OwnerReferencesPermissionEnforcement reject the Service create")
	}
}

// Older funcs pinned the whole label map in the immutable selector; keep the
// live selector on update and refuse when a pinned label changes.
func Test_preserveDeploymentSelector(t *testing.T) {
	stable := map[string]string{
		"boson.dev/function":        "true",
		"function.knative.dev/name": "f",
	}
	withDomain := func(domain string) map[string]string {
		m := map[string]string{}
		maps.Copy(m, stable)
		if domain != "" {
			m[deployer.DomainLabel] = domain
		}
		return m
	}
	newDesired := func(templateLabels map[string]string) *appsv1.Deployment {
		return &appsv1.Deployment{Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: stable},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: templateLabels},
			},
		}}
	}
	legacy := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{
		Selector: &metav1.LabelSelector{MatchLabels: withDomain("old.example.com")},
	}}

	t.Run("unchanged domain keeps the live selector", func(t *testing.T) {
		desired := newDesired(withDomain("old.example.com"))
		if err := preserveDeploymentSelector(legacy, desired, "f"); err != nil {
			t.Fatalf("unexpected refusal: %v", err)
		}
		if got := desired.Spec.Selector.MatchLabels[deployer.DomainLabel]; got != "old.example.com" {
			t.Errorf("expected the live selector preserved, pinned domain = %q", got)
		}
	})

	t.Run("changed domain refuses with recreation instructions", func(t *testing.T) {
		desired := newDesired(withDomain("new.example.com"))
		err := preserveDeploymentSelector(legacy, desired, "f")
		if err == nil {
			t.Fatal("expected a refusal for a changed pinned domain")
		}
		if !strings.Contains(err.Error(), "func delete") {
			t.Errorf("expected the refusal to point at recreation, got: %v", err)
		}
	})

	t.Run("removed domain refuses too", func(t *testing.T) {
		if err := preserveDeploymentSelector(legacy, newDesired(withDomain("")), "f"); err == nil {
			t.Fatal("expected a refusal for a removed pinned domain")
		}
	})

	t.Run("pinned user label refuses without domain wording", func(t *testing.T) {
		pinned := withDomain("")
		pinned["team"] = "a"
		legacyUser := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: pinned},
		}}
		err := preserveDeploymentSelector(legacyUser, newDesired(stable), "f")
		if err == nil {
			t.Fatal("expected a refusal for a dropped pinned user label")
		}
		if !strings.Contains(err.Error(), "team") {
			t.Errorf("expected the pinned key named, got: %v", err)
		}
		if strings.Contains(err.Error(), "domain") {
			t.Errorf("expected no domain-specific advice for a user label, got: %v", err)
		}
	})

	t.Run("current-era selector accepts a new domain without pinning it", func(t *testing.T) {
		current := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: stable},
		}}
		desired := newDesired(withDomain("new.example.com"))
		if err := preserveDeploymentSelector(current, desired, "f"); err != nil {
			t.Fatalf("unexpected refusal: %v", err)
		}
		if _, pinned := desired.Spec.Selector.MatchLabels[deployer.DomainLabel]; pinned {
			t.Error("expected the domain to stay out of the selector")
		}
	})
}

func Test_ProcessEnvs_ErrorCheckBeforeAppend(t *testing.T) {
	referencedSecrets := sets.New[string]()
	referencedConfigMaps := sets.New[string]()

	name := "MY_VAR"
	// empty secret name in the template should cause an error
	value := "{{ secret::key }}"
	envs := []fn.Env{{Name: &name, Value: &value}}

	envVars, _, err := ProcessEnvs(envs, &referencedSecrets, &referencedConfigMaps)
	if err == nil {
		t.Fatal("expected error for empty secret name")
	}
	if envVars != nil {
		t.Fatalf("expected nil envVars on error, got %d entries", len(envVars))
	}
}

func Test_createEnvFromSource_EmptyName(t *testing.T) {
	referencedSecrets := sets.New[string]()
	referencedConfigMaps := sets.New[string]()

	_, err := createEnvFromSource("{{ secret: }}", &referencedSecrets, &referencedConfigMaps)
	if err == nil {
		t.Fatal("expected error for empty source name")
	}
	if referencedSecrets.Has("") {
		t.Fatal("empty string was inserted into referencedSecrets before validation")
	}
}

func Test_createEnvVarSource_EmptyName(t *testing.T) {
	referencedSecrets := sets.New[string]()
	referencedConfigMaps := sets.New[string]()

	_, err := createEnvVarSource([]string{"secret", "", "key"}, &referencedSecrets, &referencedConfigMaps)
	if err == nil {
		t.Fatal("expected error for empty source name")
	}
	if referencedSecrets.Has("") {
		t.Fatal("empty string was inserted into referencedSecrets before validation")
	}
}

func Test_createEnvVarSource_EmptyKey(t *testing.T) {
	referencedSecrets := sets.New[string]()
	referencedConfigMaps := sets.New[string]()

	_, err := createEnvVarSource([]string{"secret", "my-secret", ""}, &referencedSecrets, &referencedConfigMaps)
	if err == nil {
		t.Fatal("expected error for empty source key")
	}
}

func Test_preserveAutoscaledReplicas(t *testing.T) {
	for _, tt := range []struct {
		name     string
		existing *appsv1.Deployment
		desired  int32
		max      *int64
		want     int32
	}{
		{"live count", &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: new(int32(6))}}, 1, nil, 6},
		{"zero becomes one", &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: new(int32(0))}}, 1, nil, 1},
		{"raised minimum", &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: new(int32(2))}}, 5, nil, 5},
		{"lowered maximum", &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: new(int32(8))}}, 1, new(int64(3)), 3},
		{"zero maximum ignored", &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: new(int32(6))}}, 1, new(int64(0)), 6},
		{"nil replicas", &appsv1.Deployment{}, 5, nil, 5},
		{"nil deployment", nil, 5, nil, 5},
	} {
		t.Run(tt.name, func(t *testing.T) {
			desired := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: &tt.desired}}
			preserveAutoscaledReplicas(tt.existing, desired, fn.Function{Scale: &fn.ScaleOptions{Max: tt.max}})
			if got := *desired.Spec.Replicas; got != tt.want {
				t.Errorf("replicas = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestPreserveServiceNetworkFields(t *testing.T) {
	tests := []struct {
		name     string
		existing *corev1.Service
	}{
		{
			name: "IPv4 single-stack",
			existing: &corev1.Service{
				Spec: corev1.ServiceSpec{
					Type:           corev1.ServiceTypeClusterIP,
					ClusterIP:      "10.96.1.42",
					ClusterIPs:     []string{"10.96.1.42"},
					IPFamilies:     []corev1.IPFamily{corev1.IPv4Protocol},
					IPFamilyPolicy: ptr.To(corev1.IPFamilyPolicySingleStack),
				},
			},
		},
		{
			name: "IPv6 single-stack",
			existing: &corev1.Service{
				Spec: corev1.ServiceSpec{
					Type:           corev1.ServiceTypeClusterIP,
					ClusterIP:      "fd00::1:42",
					ClusterIPs:     []string{"fd00::1:42"},
					IPFamilies:     []corev1.IPFamily{corev1.IPv6Protocol},
					IPFamilyPolicy: ptr.To(corev1.IPFamilyPolicySingleStack),
				},
			},
		},
		{
			name: "dual-stack",
			existing: &corev1.Service{
				Spec: corev1.ServiceSpec{
					Type:           corev1.ServiceTypeClusterIP,
					ClusterIP:      "10.96.1.42",
					ClusterIPs:     []string{"10.96.1.42", "fd00::1:42"},
					IPFamilies:     []corev1.IPFamily{corev1.IPv4Protocol, corev1.IPv6Protocol},
					IPFamilyPolicy: ptr.To(corev1.IPFamilyPolicyPreferDualStack),
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "my-func",
					Namespace:   "default",
					Labels:      map[string]string{"new": "label"},
					Annotations: map[string]string{"new": "annotation"},
				},
				Spec: corev1.ServiceSpec{
					Type:     corev1.ServiceTypeClusterIP,
					Selector: map[string]string{"new": "selector"},
					Ports: []corev1.ServicePort{
						{Name: "http", Port: 8080, Protocol: corev1.ProtocolTCP},
					},
				},
			}

			preserveServiceNetworkFields(target, tt.existing)

			if target.Spec.ClusterIP != tt.existing.Spec.ClusterIP {
				t.Errorf("expected ClusterIP %q, got %q", tt.existing.Spec.ClusterIP, target.Spec.ClusterIP)
			}
			if !reflect.DeepEqual(target.Spec.ClusterIPs, tt.existing.Spec.ClusterIPs) {
				t.Errorf("expected ClusterIPs %v, got %v", tt.existing.Spec.ClusterIPs, target.Spec.ClusterIPs)
			}
			if !reflect.DeepEqual(target.Spec.IPFamilies, tt.existing.Spec.IPFamilies) {
				t.Errorf("expected IPFamilies %v, got %v", tt.existing.Spec.IPFamilies, target.Spec.IPFamilies)
			}
			if !reflect.DeepEqual(target.Spec.IPFamilyPolicy, tt.existing.Spec.IPFamilyPolicy) {
				t.Errorf("expected IPFamilyPolicy %v, got %v", tt.existing.Spec.IPFamilyPolicy, target.Spec.IPFamilyPolicy)
			}

			// Mutable fields already present on target must remain unchanged
			if target.Labels["new"] != "label" {
				t.Errorf("expected target labels unchanged, got %v", target.Labels)
			}
			if target.Annotations["new"] != "annotation" {
				t.Errorf("expected target annotations unchanged, got %v", target.Annotations)
			}
			if target.Spec.Selector["new"] != "selector" {
				t.Errorf("expected target selector unchanged, got %v", target.Spec.Selector)
			}
			if len(target.Spec.Ports) != 1 || target.Spec.Ports[0].Port != 8080 {
				t.Errorf("expected target ports unchanged, got %v", target.Spec.Ports)
			}
		})
	}
}

func TestGenerateServiceLeavesNetworkFieldsUnset(t *testing.T) {
	d := &Deployer{}
	f := fn.Function{
		Name:    "test-func",
		Runtime: "go",
	}
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-func",
			UID:  "test-uid",
		},
	}

	labels, anns := testMeta(t, f)
	svc, err := d.generateService(f, "default", labels, anns, deployment, nil)
	if err != nil {
		t.Fatalf("generateService failed: %v", err)
	}

	// For new service creation, ClusterIP must be left unset so Kubernetes can allocate it
	if svc.Spec.ClusterIP != "" {
		t.Errorf("expected empty ClusterIP on newly generated service, got %q", svc.Spec.ClusterIP)
	}
	if svc.Spec.ClusterIPs != nil {
		t.Errorf("expected nil ClusterIPs on newly generated service, got %v", svc.Spec.ClusterIPs)
	}
	if svc.Spec.IPFamilies != nil {
		t.Errorf("expected nil IPFamilies on newly generated service, got %v", svc.Spec.IPFamilies)
	}
	if svc.Spec.IPFamilyPolicy != nil {
		t.Errorf("expected nil IPFamilyPolicy on newly generated service, got %v", svc.Spec.IPFamilyPolicy)
	}
}
