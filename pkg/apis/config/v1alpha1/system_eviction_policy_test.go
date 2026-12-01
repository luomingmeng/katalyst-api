package v1alpha1

import (
	"encoding/json"
	"os"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

func TestSystemEvictionPolicyParse(t *testing.T) {
	psi, kswapd := SystemEvictionTriggerWorkloadMemPSI, SystemEvictionTriggerSystemKswapdSteal
	tests := []struct {
		name   string
		expr   string
		source []string
		hits   map[string]bool
		want   bool
	}{
		{"default", DefaultSystemEvictionPolicy, []string{psi}, map[string]bool{psi: true}, true},
		{"and both hit", psi + " && " + kswapd, []string{psi, kswapd}, map[string]bool{psi: true, kswapd: true}, true},
		{"and one hit", psi + " && " + kswapd, []string{psi, kswapd}, map[string]bool{psi: true}, false},
		{"and with one side missing", psi + " && " + kswapd, []string{psi, kswapd}, map[string]bool{kswapd: true}, false},
		{"or one hit", psi + " || " + kswapd, []string{psi, kswapd}, map[string]bool{kswapd: true}, true},
		{"and binds tighter than or", psi + " || " + kswapd + " && " + psi, []string{psi, kswapd}, map[string]bool{kswapd: true}, false},
		{"parentheses regroup", "(" + psi + " || " + kswapd + ") && " + kswapd, []string{psi, kswapd}, map[string]bool{kswapd: true}, true},
		{"two-way and then or", "(" + psi + " && " + kswapd + ") || " + kswapd, []string{psi, kswapd}, map[string]bool{kswapd: true}, true},
		{"disabled", SystemEvictionPolicyDisabled, nil, map[string]bool{psi: true}, false},
		{"disabled inside and", psi + " && " + SystemEvictionPolicyDisabled, []string{psi}, map[string]bool{psi: true}, false},
		{"whitespace and tabs", "( " + psi + "&&\n" + kswapd + " )", []string{psi, kswapd}, map[string]bool{psi: true, kswapd: true}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			expr, err := ParseSystemEvictionPolicy(tc.expr)
			require.NoError(t, err)
			require.Equal(t, tc.want, expr.Matches(func(source string) bool { return tc.hits[source] }), tc.name)
			if len(tc.source) == 0 {
				require.Empty(t, expr.Sources())
			} else {
				require.Equal(t, tc.source, expr.Sources())
			}
		})
	}
}

func TestSystemEvictionPolicyRejectsInvalid(t *testing.T) {
	for _, expr := range []string{
		"",
		"   ",
		"workload-mem-psi &&",
		"&& workload-mem-psi",
		"(workload-mem-psi",
		"workload-mem-psi)",
		"workload-mem-psi && && system-kswapd-steal",
		"workload-mem-psi && system-kswapd-stel",
		"mem-psi",
		"workload-mem-psi & system-kswapd-steal",
		"workload-mem-psi | system-kswapd-steal",
		"!workload-mem-psi",
		"workload-mem-psi system-kswapd-steal",
	} {
		_, err := ParseSystemEvictionPolicy(expr)
		require.Error(t, err, expr)
	}

	// A valid expression inside parentheses must still be accepted.
	_, err := ParseSystemEvictionPolicy("((workload-mem-psi && system-kswapd-steal) || disabled)")
	require.NoError(t, err)

	deep := "workload-mem-psi"
	for i := 0; i < systemEvictionPolicyMaxDepth+2; i++ {
		deep = "(" + deep + ")"
	}
	_, err = ParseSystemEvictionPolicy(deep)
	require.Error(t, err)

	long := "workload-mem-psi"
	for len(long) < systemEvictionPolicyMaxLength+1 {
		long += " || workload-mem-psi"
	}
	_, err = ParseSystemEvictionPolicy(long)
	require.Error(t, err)
}

func TestSystemEvictionPolicyRoundTripAndDeepCopy(t *testing.T) {
	for _, raw := range []string{
		`{}`,
		`{"systemEvictionPolicy":""}`,
		`{"systemEvictionPolicy":"workload-mem-psi && system-kswapd-steal"}`,
		`{"systemEvictionPolicy":"(workload-mem-psi && system-kswapd-steal) || disabled"}`,
	} {
		var in MemoryPressureEvictionConfig
		require.NoError(t, json.Unmarshal([]byte(raw), &in))
		copied := in.DeepCopy()
		require.Equal(t, in.SystemEvictionPolicy, copied.SystemEvictionPolicy)
		if in.SystemEvictionPolicy != nil {
			require.NotSame(t, in.SystemEvictionPolicy, copied.SystemEvictionPolicy)
		}
	}
}

func TestSystemEvictionPolicySchema(t *testing.T) {
	data, err := os.ReadFile("../../../../config/crd/bases/config.katalyst.kubewharf.io_adminqosconfigurations.yaml")
	require.NoError(t, err)
	data, err = yaml.YAMLToJSON(data)
	require.NoError(t, err)

	var crd struct {
		Spec struct {
			Versions []struct {
				Schema struct {
					OpenAPIV3Schema struct {
						Properties map[string]interface{} `json:"properties"`
					} `json:"openAPIV3Schema"`
				} `json:"schema"`
			} `json:"versions"`
		} `json:"spec"`
	}
	require.NoError(t, json.Unmarshal(data, &crd))

	var node interface{} = map[string]interface{}{"properties": crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties}
	for _, key := range []string{"spec", "config", "evictionConfig", "memoryPressureEvictionConfig", "systemEvictionPolicy"} {
		node = node.(map[string]interface{})["properties"].(map[string]interface{})[key]
		require.NotNil(t, node, key)
	}
	field := node.(map[string]interface{})
	require.Equal(t, "string", field["type"])
	require.Equal(t, float64(systemEvictionPolicyMaxLength), field["maxLength"])
	require.Equal(t, float64(1), field["minLength"])
	require.Contains(t, field["pattern"], "workload-mem-psi")
	require.NotContains(t, field, "default")

	// k8s 1.18 compatibility: a 1.18 apiserver rejects a CRD that carries
	// x-kubernetes-validations (CEL, only recognized from 1.23 alpha). The
	// expressive grammar checks therefore stay in ParseSystemEvictionPolicy and
	// the CRD keeps only OpenAPI v3 scalar keywords.
	require.NotContains(t, field, "x-kubernetes-validations")
	require.NotContains(t, field, "x-kubernetes-preserve-unknown-fields")
	// The apiserver compiles `pattern` with Go's RE2 engine, so the emitted
	// pattern must be RE2-valid on the 1.18 validation path.
	pattern := field["pattern"].(string)
	_, err = regexp.Compile(pattern)
	require.NoError(t, err, "pattern must compile with RE2")
	// A grammar-valid expression must pass the CRD pattern; a structurally
	// invalid one is only rejected by the agent-side parser.
	require.Regexp(t, pattern, "disabled")
	require.Regexp(t, pattern, "(workload-mem-psi && system-kswapd-steal) || system-kswapd-steal")
}
