package compose

import (
	"fmt"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

// pullPolicy says what becomes of when Docker would download the image of a service. None
// of the texts has the policy, because the .env can give it.
func (s *service) pullPolicy(key string, loaded option) {
	switch policy, _, err := loaded.GetPullPolicy(); {
	case err != nil: // the error has the policy
		s.stopAt(key, notCompose)
	case policy == types.PullPolicyNever:
		s.stopAt(key, "This service forbids downloads. Nori needs an image it can download from a registry.")
	case policy == types.PullPolicyBuild:
		s.hasToBuild = true
		s.stopAt(key, "This service requires a build. Publish the image, set the image name and remove pull_policy.")
	default:
		s.differ(s.name, key, "Nori downloads the image from the registry during import and keeps that version until you ask for another.")
	}
}

// platform compares the platform of a service with the one of the machine, which is the
// only one that the plan names. An empty one is none, as in Compose.
func (s *service) platform(key, platform string) {
	if platform == "" {
		return
	}
	architecture := s.machine.Architecture
	if !s.machine.runs(platform) {
		s.stopAt(key, fmt.Sprintf(
			"Nori can only run images for linux/%s on this machine. Choose a matching machine or change platform.", architecture))
		return
	}
	s.differ(s.name, key, fmt.Sprintf("Nori uses the machine's platform, linux/%s. It does not save a platform override.", architecture))
}

// runs reports whether a platform is the one of the machine. Any variant but v8 of arm64
// could be more than the machine has, and it does not say which one that is.
func (m Machine) runs(platform string) bool {
	switch strings.ToLower(platform) {
	case "linux/amd64", "linux/x86_64":
		return m.Architecture == "amd64"
	case "linux/arm64", "linux/aarch64", "linux/arm64/v8", "linux/aarch64/v8":
		return m.Architecture == "arm64"
	default:
		return false
	}
}
