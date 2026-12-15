package cluster

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
)

// knativeReleaseBaseURL is where the Knative Serving, Eventing and
// net-contour release manifests are downloaded from. Tests point it at a
// local server.
var knativeReleaseBaseURL = "https://github.com/knative"

// installServing installs Knative Serving CRDs and core components.
func installServing(ctx context.Context, cfg ClusterConfig, out io.Writer) error {
	start := time.Now()
	status(out, "Installing Serving")
	fmt.Fprintf(out, "Version: %s\n", servingVersion)

	// CRDs
	err := run(ctx, out, "",
		cfg.kubectl(), "apply", "--filename",
		fmt.Sprintf("%s/serving/releases/download/knative-%s/serving-crds.yaml", knativeReleaseBaseURL, servingVersion))
	if err != nil {
		return fmt.Errorf("applying serving CRDs: %w", err)
	}

	err = run(ctx, out, "",
		cfg.kubectl(), "wait", "--for=condition=Established", "--all", "crd", "--timeout=5m")
	if err != nil {
		return fmt.Errorf("waiting for CRDs: %w", err)
	}

	// Core
	url := fmt.Sprintf("%s/serving/releases/download/knative-%s/serving-core.yaml", knativeReleaseBaseURL, servingVersion)
	if err := applyURL(ctx, out, cfg, url); err != nil {
		return fmt.Errorf("applying serving core: %w", err)
	}

	if err := waitDeployments(ctx, out, cfg, "knative-serving", "10m"); err != nil {
		return fmt.Errorf("waiting for serving core: %w", err)
	}

	_ = run(ctx, out, "", cfg.kubectl(), "get", "pod", "-A")
	success(out, "Knative Serving", time.Since(start))
	return nil
}

// configureDNS patches the Knative Serving config-domain to use the configured domain.
func configureDNS(ctx context.Context, cfg ClusterConfig, out io.Writer) error {
	start := time.Now()
	status(out, "Configuring DNS")

	var lastErr error
	for i := 0; i < 10; i++ {
		lastErr = run(ctx, out, "", cfg.kubectl(),
			"patch", "configmap/config-domain",
			"--namespace", "knative-serving",
			"--type", "merge",
			"--patch", fmt.Sprintf(`{"data":{"%s":""}}`, cfg.Domain))
		if lastErr == nil {
			success(out, "DNS", time.Since(start))
			return nil
		}
		fmt.Fprintln(out, "Retrying...")
		if err := wait(ctx, 5*time.Second); err != nil {
			return err
		}
	}
	return fmt.Errorf("unable to set Knative domain after 10 attempts: %w", lastErr)
}

// installContour installs the Contour ingress controller (contour-external)
// used by standard Kubernetes Ingress objects (registry.localtest.me, broker
// host, etc.). Mirrors the Contour half of hack/cluster.sh networking().
// Does not install knative net-contour or patch Serving — that is installNetworking.
func installContour(ctx context.Context, cfg ClusterConfig, out io.Writer) error {
	status(out, "Installing Ingress Controller (Contour)")
	fmt.Fprintf(out, "Version: %s\n", contourVersion)

	fmt.Fprintln(out, "Installing a configured Contour.")
	contourURL := fmt.Sprintf("%s/net-contour/releases/download/knative-%s/contour.yaml", knativeReleaseBaseURL, contourVersion)
	contourYAML, err := httpGet(ctx, contourURL)
	if err != nil {
		return fmt.Errorf("downloading contour YAML: %w", err)
	}

	modifiedYAML, err := addContourIPv6Args(contourYAML)
	if err != nil {
		return fmt.Errorf("modifying contour YAML: %w", err)
	}

	if err := run(ctx, out, modifiedYAML, cfg.kubectl(), "apply", "-f", "-"); err != nil {
		return fmt.Errorf("applying contour: %w", err)
	}

	if err := waitContour(ctx, out, cfg); err != nil {
		return err
	}

	fmt.Fprintln(out, "Patching contour to prefer dual-stack")
	err = run(ctx, out, "",
		cfg.kubectl(), "patch", "-n", "contour-external", "svc/envoy",
		"--type", "merge",
		"--patch", `{"spec":{"ipFamilyPolicy":"PreferDualStack"}}`)
	if err != nil {
		return fmt.Errorf("patching contour dual-stack: %w", err)
	}

	return waitContour(ctx, out, cfg)
}

// waitContour waits for the contour-external Deployment and envoy
// DaemonSet.
func waitContour(ctx context.Context, out io.Writer, cfg ClusterConfig) error {
	if err := waitDeployments(ctx, out, cfg, "contour-external", "10m"); err != nil {
		return fmt.Errorf("waiting for contour: %w", err)
	}
	if err := waitRollout(ctx, out, cfg, "contour-external", "daemonset/envoy", "10m"); err != nil {
		return fmt.Errorf("waiting for envoy: %w", err)
	}
	return nil
}

// installNetworking installs Contour and configures Knative Serving to use it.
// Mirrors hack/cluster.sh networking() (Contour + net-contour + Serving patches).
// Callers that need Contour without Serving (e.g. --serving=false + registry
// host Ingress) should use installContour only.
func installNetworking(ctx context.Context, cfg ClusterConfig, out io.Writer) error {
	start := time.Now()

	if err := installContour(ctx, cfg, out); err != nil {
		return err
	}

	fmt.Fprintln(out, "Installing the Knative Contour controller.")
	netContourURL := fmt.Sprintf("%s/net-contour/releases/download/knative-%s/net-contour.yaml", knativeReleaseBaseURL, contourVersion)
	if err := run(ctx, out, "", cfg.kubectl(), "apply", "-f", netContourURL); err != nil {
		return fmt.Errorf("applying net-contour: %w", err)
	}

	if err := waitDeployments(ctx, out, cfg, "knative-serving", "10m"); err != nil {
		return fmt.Errorf("waiting for net-contour: %w", err)
	}

	fmt.Fprintln(out, "Configuring Knative Serving to use Contour.")
	err := run(ctx, out, "",
		cfg.kubectl(), "patch", "configmap/config-network",
		"--namespace", "knative-serving",
		"--type", "merge",
		"--patch", `{"data":{"ingress-class":"contour.ingress.networking.knative.dev"}}`)
	if err != nil {
		return fmt.Errorf("configuring contour ingress: %w", err)
	}

	fmt.Fprintln(out, "Patch domain-template")
	err = run(ctx, out, "",
		cfg.kubectl(), "patch", "-n", "knative-serving", "cm/config-network",
		"--patch", `{"data":{"domain-template":"{{.Name}}-{{.Namespace}}-ksvc.{{.Domain}}"}}`)
	if err != nil {
		return fmt.Errorf("patching domain-template: %w", err)
	}

	if err := waitDeployments(ctx, out, cfg, "knative-serving", "10m"); err != nil {
		return fmt.Errorf("waiting for serving: %w", err)
	}

	success(out, "Ingress", time.Since(start))
	return nil
}

// addContourIPv6Args modifies the Contour deployment YAML to add
// --envoy-service-http-address=:: and --envoy-service-https-address=:: args.
// This replaces the yq pipeline from the shell script. The input is split
// on the multi-document separator and each non-empty chunk is decoded
// individually, which avoids the k8s YAML decoder's quirk of returning a
// string-compared "Object 'Kind' is missing" error for empty documents.
func addContourIPv6Args(yamlContent string) (string, error) {
	var docs []unstructured.Unstructured
	for _, chunk := range splitYAMLDocs(yamlContent) {
		var obj unstructured.Unstructured
		if err := yaml.NewYAMLOrJSONDecoder(strings.NewReader(chunk), 4096).Decode(&obj); err != nil {
			return "", fmt.Errorf("decoding YAML: %w", err)
		}
		if obj.Object == nil {
			continue
		}

		if obj.GetKind() == "Deployment" && obj.GetName() == "contour" {
			containers, found, err := unstructured.NestedSlice(obj.Object, "spec", "template", "spec", "containers")
			if err == nil && found && len(containers) > 0 {
				container := containers[0].(map[string]any)
				argsRaw, _, _ := unstructured.NestedStringSlice(container, "args")
				args := append(argsRaw,
					"--envoy-service-http-address=::",
					"--envoy-service-https-address=::",
				)
				container["args"] = toAnySlice(args)
				containers[0] = container
				_ = unstructured.SetNestedSlice(obj.Object, containers, "spec", "template", "spec", "containers")
			}
		}

		docs = append(docs, obj)
	}

	var buf bytes.Buffer
	for i, doc := range docs {
		if i > 0 {
			buf.WriteString("---\n")
		}
		b, err := doc.MarshalJSON()
		if err != nil {
			return "", fmt.Errorf("marshaling document: %w", err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}

	return buf.String(), nil
}

// splitYAMLDocs splits a multi-document YAML string on the "---" separator
// and returns non-empty documents. Whitespace-only chunks are skipped.
func splitYAMLDocs(content string) []string {
	var docs []string
	for _, chunk := range strings.Split(content, "\n---") {
		if strings.TrimSpace(chunk) == "" {
			continue
		}
		docs = append(docs, chunk)
	}
	return docs
}

func toAnySlice(ss []string) []any {
	result := make([]any, len(ss))
	for i, s := range ss {
		result[i] = s
	}
	return result
}
