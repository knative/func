package cluster

// Component versions - Kubernetes and Knative ecosystem components installed
// into the cluster. Keep them in step with the versions CI installs with
// hack/cluster.sh: hack/component-versions.json, and MetalLB in cluster.sh.
const (
	kindNodeVersion      = "v1.36.1@sha256:3489c7674813ba5d8b1a9977baea8a6e553784dab7b84759d1014dbd78f7ebd5"
	servingVersion       = "v1.24.2"
	eventingVersion      = "v1.24.1"
	contourVersion       = "v1.24.1"
	tektonVersion        = "v1.1.0"
	pacVersion           = "v0.35.2"
	kedaVersion          = "v2.17.0"
	kedaHTTPAddOnVersion = "v0.12.0"
	metalLBVersion       = "v0.13.7"
	strimziVersion       = "1.3.0" // keep in sync with Strimzi in hack/component-versions.json
)

// Tool versions — only tools we download and manage.
const (
	kubectlVersion = "1.36.7"
	kindVersion    = "0.32.0"
	actVersion     = "0.2.88"
)

// kubectlChecksums pins the expected SHA-256 of the kubectl binary for each
// supported os/arch at kubectlVersion. Update in lockstep with kubectlVersion.
// Sourced from https://dl.k8s.io/v<version>/bin/<os>/<arch>/kubectl.sha256.
var kubectlChecksums = map[string]string{
	"linux/amd64":  "b08f96b43904747897fe569b3c51056b00ddfc67847f6db1bf9fe0c9583a2d26",
	"linux/arm64":  "4e83edb4cc75beae9dc7cfb42be71899d5397a7b6a2384fbe1ae163d4f544aaf",
	"darwin/amd64": "ca582ece9c1156578698c903ea6c3da015da753b3206e1274cbaa2be86d1545b",
	"darwin/arm64": "a6d4cd1d1b3806b152595637d3925f9cf349ce40e1809298829aba7670f6d4e9",
}

// kindChecksums pins the expected SHA-256 of the kind binary for each
// supported os/arch at kindVersion. Update in lockstep with kindVersion.
// Sourced from the kind-<os>-<arch>.sha256sum files on the GitHub release.
var kindChecksums = map[string]string{
	"linux/amd64":  "50030de23cf40a18505f20426f6a8506bedf13c6e509244bd1fa9463721b0f54",
	"linux/arm64":  "b92cd615e97585de8ddade28ed5cd7feb4248d717c233eea5b03c37298900f5d",
	"darwin/amd64": "295ac6d0d634c9819c9907df45e3017d1f13166bd13c3404c45e79f7faa47498",
	"darwin/arm64": "dca67911095a110c2b5c36e26df6cac860c602033e456c0db47be498cdef1ebb",
}

// actChecksums pins the expected SHA-256 of the act release tarball for each
// supported os/arch at actVersion. Update in lockstep with actVersion.
// Sourced from https://github.com/nektos/act/releases/download/v<version>/checksums.txt.
var actChecksums = map[string]string{
	"linux/amd64":  "1eb9996682dfcc053ac8f3f90f2ec50376f0cdfc229712d82da03d673c63a2b3",
	"linux/arm64":  "94d87738f7ea6650782c8505366c758c99db54cc67bd8c711583478c93305d78",
	"darwin/amd64": "887cd13013fdd866f80872ef2b473b7d34af6c2e366cc77542c9b75dceea7a82",
	"darwin/arm64": "5f52aa4151c1cc762b246534a7f5633ae2b4b89aa036fbba7d9ccf04ca37acd9",
}
