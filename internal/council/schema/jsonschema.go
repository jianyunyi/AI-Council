package schema

// Versioned names are sent separately from the JSON Schema because the
// Responses strict subset does not need metadata keywords in the schema body.
const (
	ExecutionPlanV1SchemaName = "execution_plan_v1"
	RedTeamReportV1SchemaName = "red_team_report_v1"
	GroupReviewV1SchemaName   = "group_review_v1"
	GroupResultV1SchemaName   = "group_result_v1"
)

const executionPlanV1Schema = `{"type":"object","additionalProperties":false,"properties":{"version":{"type":"integer","enum":[1]},"patches":{"type":"array","items":{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string"},"unified_diff":{"type":"string"},"before_hash":{"type":"string"}},"required":["path","unified_diff","before_hash"]}},"commands":{"type":"array","items":{"type":"object","additionalProperties":false,"properties":{"executable":{"type":"string"},"args":{"type":"array","items":{"type":"string"}},"work_dir":{"type":"string"},"timeout_seconds":{"type":"integer"},"purpose":{"type":"string"}},"required":["executable","args","work_dir","timeout_seconds","purpose"]}},"verification_commands":{"type":"array","items":{"type":"object","additionalProperties":false,"properties":{"executable":{"type":"string"},"args":{"type":"array","items":{"type":"string"}},"work_dir":{"type":"string"},"timeout_seconds":{"type":"integer"},"purpose":{"type":"string"}},"required":["executable","args","work_dir","timeout_seconds","purpose"]}},"acceptance":{"type":"array","items":{"type":"string"}},"recovery":{"type":"array","items":{"type":"string"}}},"required":["version","patches","commands","verification_commands","acceptance","recovery"]}`

const redTeamReportV1Schema = `{"type":"object","additionalProperties":false,"properties":{"blocking":{"type":"array","items":{"type":"string"}},"non_blocking":{"type":"array","items":{"type":"string"}},"recommendation":{"type":"string"}},"required":["blocking","non_blocking","recommendation"]}`

const groupReviewV1Schema = `{"type":"object","additionalProperties":false,"properties":{"verdict":{"type":"string","enum":["approve","request_changes","reject"]},"rationale":{"type":"string"}},"required":["verdict","rationale"]}`

const groupResultV1Schema = `{"type":"object","additionalProperties":false,"properties":{"summary_md":{"type":"string"},"acceptance_report":{"type":"array","items":{"type":"object","additionalProperties":false,"properties":{"acceptance":{"type":"string"},"status":{"type":"string","enum":["met","unmet","unknown"]},"evidence":{"type":"string"}},"required":["acceptance","status","evidence"]}}},"required":["summary_md","acceptance_report"]}`

func ExecutionPlanV1JSONSchema() []byte { return []byte(executionPlanV1Schema) }

func RedTeamReportV1JSONSchema() []byte { return []byte(redTeamReportV1Schema) }

func GroupReviewV1JSONSchema() []byte { return []byte(groupReviewV1Schema) }

func GroupResultV1JSONSchema() []byte { return []byte(groupResultV1Schema) }
