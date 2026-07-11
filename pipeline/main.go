// CloudLabsPipeline builds application images from their Dockerfiles.
package main

import (
	"dagger/cloud-labs-pipeline/internal/dagger"
)

type CloudLabsPipeline struct{}

// Build builds source with its Dockerfile and returns a portable image tarball.
func (m *CloudLabsPipeline) Build(
	source *dagger.Directory,
	// +optional
	// +default="Dockerfile"
	dockerfile string,
) *dagger.File {
	return source.
		DockerBuild(dagger.DirectoryDockerBuildOpts{Dockerfile: dockerfile}).
		AsTarball(dagger.ContainerAsTarballOpts{
			MediaTypes: dagger.ImageMediaTypesDocker,
		})
}
