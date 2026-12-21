package schema

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVersionedJSONSchemasMatchArtifactTypesAndStrictObjectRules(t *testing.T) {
	type review struct {
		Verdict   string `json:"verdict"`
		Rationale string `json:"rationale"`
	}
	type acceptance struct {
		Acceptance string `json:"acceptance"`
		Status     string `json:"status"`
		Evidence   string `json:"evidence"`
	}
	type result struct {
		SummaryMD        string       `json:"summary_md"`
		AcceptanceReport []acceptance `json:"acceptance_report"`
	}
	for _, tc := range []struct {
		name   string
		data   []byte
		typeOf reflect.Type
	}{
		{ExecutionPlanV1SchemaName, ExecutionPlanV1JSONSchema(), reflect.TypeOf(ExecutionPlan{})},
		{RedTeamReportV1SchemaName, RedTeamReportV1JSONSchema(), reflect.TypeOf(RedTeamReport{})},
		{GroupReviewV1SchemaName, GroupReviewV1JSONSchema(), reflect.TypeOf(review{})},
		{GroupResultV1SchemaName, GroupResultV1JSONSchema(), reflect.TypeOf(result{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var root map[string]any
			require.NoError(t, json.Unmarshal(tc.data, &root))
			assertStrictSchemaMatchesType(t, root, tc.typeOf)
			properties := root["properties"].(map[string]any)
			switch tc.name {
			case ExecutionPlanV1SchemaName:
				version := properties["version"].(map[string]any)
				require.Equal(t, []any{float64(1)}, version["enum"])
			case GroupReviewV1SchemaName:
				verdict := properties["verdict"].(map[string]any)
				require.Equal(t, []any{"approve", "request_changes", "reject"}, verdict["enum"])
			case GroupResultV1SchemaName:
				items := properties["acceptance_report"].(map[string]any)["items"].(map[string]any)
				status := items["properties"].(map[string]any)["status"].(map[string]any)
				require.Equal(t, []any{"met", "unmet", "unknown"}, status["enum"])
			}
		})
	}
}

func assertStrictSchemaMatchesType(t *testing.T, node map[string]any, typ reflect.Type) {
	t.Helper()
	switch typ.Kind() {
	case reflect.Struct:
		require.Equal(t, "object", node["type"])
		require.Equal(t, false, node["additionalProperties"])
		properties, ok := node["properties"].(map[string]any)
		require.True(t, ok)
		required, ok := node["required"].([]any)
		require.True(t, ok)
		expected := make([]any, 0, typ.NumField())
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			name := strings.Split(field.Tag.Get("json"), ",")[0]
			expected = append(expected, name)
			child, ok := properties[name].(map[string]any)
			require.True(t, ok, "schema field %s is missing", name)
			assertStrictSchemaMatchesType(t, child, field.Type)
		}
		require.Len(t, properties, len(expected))
		require.ElementsMatch(t, expected, required, "strict schemas require every declared property")
	case reflect.Slice:
		require.Equal(t, "array", node["type"])
		items, ok := node["items"].(map[string]any)
		require.True(t, ok)
		assertStrictSchemaMatchesType(t, items, typ.Elem())
	case reflect.String:
		require.Equal(t, "string", node["type"])
	case reflect.Int:
		require.Equal(t, "integer", node["type"])
	default:
		t.Fatalf("unhandled artifact field type %v", typ)
	}
}
