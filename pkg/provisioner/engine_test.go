package provisioner

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The backward-compatibility contract, in one test.
//
// Every platform built with plasmactl v1 has `metal_provider: scaleway` in
// its platform.yaml, and every machine behind that value is a Dedibox. The
// value therefore has to keep meaning Dedibox. Elastic Metal — a different
// Scaleway product, with real Terraform resources — gets its own name, so a
// platform can choose either without the other changing meaning.
func TestEngineKindFor(t *testing.T) {
	cases := map[string]EngineKind{
		"scaleway_dedibox":       EngineDedibox,
		"scaleway_elastic_metal": EngineTofu,
		"scaleway":               EngineDedibox, // deprecated, must keep meaning Dedibox
		"ovh":                    EngineTofu,
		"hetzner":                EngineTofu,
		"aws":                    EngineTofu,
	}
	for provider, want := range cases {
		assert.Equal(t, want, EngineKindFor(provider), "provider %q", provider)
	}
}

// An unknown provider must not quietly become the Dedibox engine and start
// ordering hardware. It falls to OpenTofu, which fails with "no HCL template
// registered".
func TestEngineKindFor_UnknownFallsToTofu(t *testing.T) {
	assert.Equal(t, EngineTofu, EngineKindFor("some-new-cloud"))
	assert.Equal(t, EngineTofu, EngineKindFor(""))
}

// Every provider routed to OpenTofu must actually have a template, or the
// failure arrives at Prepare time on a platform someone is trying to build.
func TestEveryTofuProviderHasATemplate(t *testing.T) {
	for provider, kind := range providerEngines {
		if kind != EngineTofu {
			continue
		}
		_, ok := providerTemplates[provider]
		assert.True(t, ok, "provider %q routes to OpenTofu but has no HCL template", provider)
	}
}

// Dedibox needs an IAM key. A v1 platform carries an online.net token in
// api.token, which this API rejects — so say so here rather than let it fail
// as an opaque 401 several calls later.
func TestNewEngine_DediboxRejectsTheLegacyToken(t *testing.T) {
	_, err := NewEngine("p", ProviderConfig{
		Provider: "scaleway",
		APIToken: "0123456789abcdef0123456789abcdef01234567",
		Zone:     "fr-par-1",
	}, true, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "IAM API key")
	assert.Contains(t, err.Error(), "online.net token")
}

func TestNewEngine_DediboxWithIAMKey(t *testing.T) {
	e, err := NewEngine("p", ProviderConfig{
		Provider:          "scaleway",
		ScalewayAccessKey: "SCWXXXXXXXXXXXXXXXXX",
		ScalewaySecretKey: "11111111-2222-3333-4444-555555555555",
		ProjectID:         "99999999-8888-7777-6666-555555555555",
		Zone:              "fr-par-1",
	}, true, false)
	require.NoError(t, err)
	require.NotNil(t, e)
	assert.Equal(t, "", e.WorkDir(), "the Dedibox engine writes nothing to disk")
	assert.NoError(t, e.Close())
}

// A Dedibox platform with no zone set — a v1 platform.yaml may carry only a
// datacenter name — must still build a client rather than refuse.
func TestNewEngine_DediboxDefaultsTheZone(t *testing.T) {
	e, err := NewEngine("p", ProviderConfig{
		Provider:          "scaleway",
		ScalewayAccessKey: "SCWXXXXXXXXXXXXXXXXX",
		ScalewaySecretKey: "11111111-2222-3333-4444-555555555555",
		Region:            "DC5",
	}, true, false)
	require.NoError(t, err)
	require.NotNil(t, e)
}

// tofuEngine refuses to plan before Prepare: planning an empty working
// directory succeeds in tofu and reports no changes, which would read as
// "nothing to do" on a platform that has everything to do.
func TestTofuEngine_PlanBeforePrepare(t *testing.T) {
	e := &tofuEngine{}
	_, err := e.Plan(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Prepare must be called")
}

// Both engines satisfy the port.
func TestBothEnginesImplementThePort(t *testing.T) {
	var _ Engine = (*tofuEngine)(nil)
	var _ Engine = (*dediboxEngine)(nil)
}
