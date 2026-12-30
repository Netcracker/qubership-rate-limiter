package charts

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGlobalRateLimitMatchesEnvoyFilter(t *testing.T) {
	args := []string{
		"--set", "gateways.private.failClosed=true",
		"--set", "gateways.public.timeout=0.2s",
		"--set", "filter.grpcAsResourceExhausted=true",
		"--set", "runtime.enforcedPercent=35",
		"--set", "BASELINE_ORIGIN=base",
	}
	istio := ofKind(render(t, serviceChart, "sat", args...), envoyFilterKind)
	objects := render(t, serviceChart, "sat", append(args, "--set", "SERVICE_MESH_TYPE=Core")...)
	assert.Empty(t, ofKind(objects, envoyFilterKind))
	meshes := ofKind(objects, "Mesh")
	require.Len(t, meshes, 2)
	require.Len(t, istio, 2)
	for _, mesh := range meshes {
		assert.Equal(t, "core.netcracker.com/v1", mesh.at("apiVersion").str2())
		assert.Equal(t, "GlobalRateLimit", mesh.at("subKind").str2())
		assert.Equal(t, "core-operator", mesh.at("metadata", "labels", "app.kubernetes.io/processed-by-operator").str2())
		assert.Equal(t, "sat", mesh.at("metadata", "namespace").str2())
		assert.Equal(t, true, mesh.at("spec", "exists").v)
		gateways := strs(mesh.at("spec", "gateways"))
		require.Len(t, gateways, 1)
		found := false
		for _, filter := range istio {
			if filter.at("spec", "targetRefs").list()[0].at("name").str2()+"-service" != gateways[0] {
				continue
			}
			found = true
			assert.Equal(t, rateLimitFilterOf(t, filter), mesh.at("spec", "typed_config"))
			patches := filter.at("spec", "configPatches").list()
			require.Len(t, patches, 2)
			assert.Equal(t, patches[1].at("patch", "value", "rate_limits"), mesh.at("spec", "rate_limits"))
		}
		assert.True(t, found, "matching gateway %s", gateways[0])
	}
}

func TestGlobalRateLimitDisabledGateway(t *testing.T) {
	objects := render(t, serviceChart, "biz", "--set", "SERVICE_MESH_TYPE=Core,gateways.public.enabled=false")
	meshes := ofKind(objects, "Mesh")
	require.Len(t, meshes, 2)
	for _, mesh := range meshes {
		if mesh.name() == "rate-limiter-public" {
			assert.Equal(t, false, mesh.at("spec", "exists").v)
			assert.Nil(t, mesh.at("spec", "typed_config").v)
			assert.Nil(t, mesh.at("spec", "rate_limits").v)
			return
		}
	}
	t.Fatal("missing public gateway removal")
}
