// CloudLabsPipeline builds application images from their Dockerfiles.
package main

import (
	"dagger/cloud-labs-pipeline/internal/dagger"
)

type CloudLabsPipeline struct{}

// Build builds source with its Dockerfile and returns a portable image tarball.
// When target is set, the stage named by target is built instead of the final image.
func (m *CloudLabsPipeline) Build(
	source *dagger.Directory,
	// +optional
	// +default="Dockerfile"
	dockerfile string,
	// +optional
	target string,
) *dagger.File {
	return source.
		DockerBuild(dagger.DirectoryDockerBuildOpts{Dockerfile: dockerfile, Target: target}).
		AsTarball(dagger.ContainerAsTarballOpts{
			MediaTypes: dagger.ImageMediaTypesDocker,
		})
}
