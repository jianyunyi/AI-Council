package council

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/aicouncil/aicouncil/internal/app/aimodel"
	"github.com/aicouncil/aicouncil/internal/security/providerkeys"
	"github.com/aicouncil/aicouncil/internal/security/rbac"
	storage "github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
	"github.com/zeromicro/go-zero/rest/pathvar"
)

type aiModelEnvelope struct {
	Data  aimodel.View `json:"data"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func seedAIModelsAPI(t *testing.T) (*API, providerkeys.Profile) {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "aimodels.db"))
	require.NoError(t, err)
	keyService, err := providerkeys.New(db, bytes.Repeat([]byte{9}, 32))
	require.NoError(t, err)
	profile, err := keyService.Create(context.Background(), "alice", "openai", "gpt-4o", "sk-test-key")
	require.NoError(t, err)
	api := NewPersistentAPI(db)
	require.NotNil(t, InstallAIModels(api))
	return api, profile
}

var (
	aiAdmin  = &rbac.Identity{UserID: "alice", Permissions: []string{"ai_model:manage"}}
	aiReader = &rbac.Identity{UserID: "bob", Permissions: []string{"provider:read"}}
	aiWSRead = &rbac.Identity{UserID: "carol", Permissions: []string{"model_workspace:read"}}
	aiNobody = &rbac.Identity{UserID: "dave", Permissions: []string{}}
)

func callAIModel(t *testing.T, handler http.HandlerFunc, method, target, body string, identity *rbac.Identity, vars map[string]string) (int, []byte) {
	t.Helper()
	var reader *bytes.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, reader)
	if vars != nil {
		req = pathvar.WithVars(req, vars)
	}
	if identity != nil {
		req = req.WithContext(context.WithValue(req.Context(), identityContextKey{}, *identity))
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestAIModelEndpointsCreateListAndPermissions(t *testing.T) {
	api, profile := seedAIModelsAPI(t)

	// Create requires ai_model:manage.
	code, raw := callAIModel(t, api.createAIModel, http.MethodPost, "/api/v1/ai-models",
		`{"provider_profile_id":"`+profile.ID+`","model":"gpt-4o","handle":"GPT-4O"}`, aiReader, nil)
	require.Equal(t, http.StatusForbidden, code, string(raw))

	code, raw = callAIModel(t, api.createAIModel, http.MethodPost, "/api/v1/ai-models",
		`{"provider_profile_id":"`+profile.ID+`","model":"gpt-4o","handle":"GPT-4O"}`, aiAdmin, nil)
	require.Equal(t, http.StatusCreated, code, string(raw))
	require.NotContains(t, string(raw), "sk-test-key")
	var created aiModelEnvelope
	require.NoError(t, json.Unmarshal(raw, &created))
	require.Equal(t, "gpt-4o", created.Data.Handle)
	require.NotNil(t, created.Data.Workspace)
	require.Equal(t, "model_private", created.Data.Workspace.Kind)

	// The backing workspace record carries the model_private kind.
	var wsRecord storage.WorkspaceRecord
	require.NoError(t, api.db.Where("id = ?", created.Data.Workspace.WorkspaceID).First(&wsRecord).Error)
	require.Equal(t, "model_private", wsRecord.Kind)
	require.Equal(t, "models/gpt-4o", wsRecord.RunnerPath)

	// Validation errors surface with their stable codes.
	code, raw = callAIModel(t, api.createAIModel, http.MethodPost, "/api/v1/ai-models",
		`{"provider_profile_id":"missing","model":"gpt-4o","handle":"other"}`, aiAdmin, nil)
	require.Equal(t, http.StatusUnprocessableEntity, code, string(raw))
	require.Contains(t, string(raw), "profile_not_found")
	code, raw = callAIModel(t, api.createAIModel, http.MethodPost, "/api/v1/ai-models",
		`{"provider_profile_id":"`+profile.ID+`","model":"gpt-unknown","handle":"other"}`, aiAdmin, nil)
	require.Equal(t, http.StatusUnprocessableEntity, code, string(raw))
	require.Contains(t, string(raw), "model_not_offered")

	// List is readable with provider:read, forbidden with no permissions.
	code, raw = callAIModel(t, api.listAIModels, http.MethodGet, "/api/v1/ai-models", "", &rbac.Identity{UserID: "alice", Permissions: []string{"provider:read"}}, nil)
	require.Equal(t, http.StatusOK, code, string(raw))
	require.Contains(t, string(raw), "gpt-4o")
	code, _ = callAIModel(t, api.listAIModels, http.MethodGet, "/api/v1/ai-models", "", aiNobody, nil)
	require.Equal(t, http.StatusForbidden, code)

	// Workspace view requires model_workspace:read (or manage).
	vars := map[string]string{"id": created.Data.ID}
	code, _ = callAIModel(t, api.getAIModelWorkspace, http.MethodGet, "/api/v1/ai-models/"+created.Data.ID+"/workspace", "", aiReader, vars)
	require.Equal(t, http.StatusForbidden, code)
	code, raw = callAIModel(t, api.getAIModelWorkspace, http.MethodGet, "/api/v1/ai-models/"+created.Data.ID+"/workspace", "", aiWSRead, vars)
	require.Equal(t, http.StatusNotFound, code, string(raw))
	code, raw = callAIModel(t, api.getAIModelWorkspace, http.MethodGet, "/api/v1/ai-models/"+created.Data.ID+"/workspace", "", &rbac.Identity{UserID: "alice", Permissions: []string{"model_workspace:read"}}, vars)
	require.Equal(t, http.StatusOK, code, string(raw))
	require.Contains(t, string(raw), created.Data.Workspace.WorkspaceID)

	// Retry requires ai_model:manage (state-dependent retry semantics are
	// covered by the aimodel service tests; the async provisioner makes the
	// workspace status here timing-dependent).
	code, _ = callAIModel(t, api.retryAIModelWorkspace, http.MethodPost, "/api/v1/ai-models/"+created.Data.ID+"/workspace/retry", "", aiReader, vars)
	require.Equal(t, http.StatusForbidden, code)
}

func TestAIModelEndpointsUnavailableWithoutInstall(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "bare.db"))
	require.NoError(t, err)
	api := NewPersistentAPI(db) // InstallAIModels not called
	code, raw := callAIModel(t, api.listAIModels, http.MethodGet, "/api/v1/ai-models", "", aiAdmin, nil)
	require.Equal(t, http.StatusServiceUnavailable, code, string(raw))
	require.Contains(t, string(raw), "ai_models_unavailable")
}

func TestAIModelEndpointsTenantOwnership(t *testing.T) {
	api, aliceProfile := seedAIModelsAPI(t)
	ctx := context.Background()
	require.NoError(t, api.db.Create(&storage.ProviderProfileRecord{
		ID: "pp_bob", OwnerUserID: "bob", Provider: "openai", Model: "bob-private-model", APIKeyCiphertext: []byte("test-ciphertext"),
	}).Error)
	bob := &rbac.Identity{UserID: "bob", Permissions: []string{"ai_model:manage", "provider:read", "model_workspace:read"}}
	admin := &rbac.Identity{UserID: "root", Permissions: []string{"admin:*", "ai_model:manage"}}
	create := func(identity *rbac.Identity, profileID, model, handle string) aimodel.View {
		t.Helper()
		code, raw := callAIModel(t, api.createAIModel, http.MethodPost, "/api/v1/ai-models",
			`{"provider_profile_id":"`+profileID+`","model":"`+model+`","handle":"`+handle+`"}`, identity, nil)
		require.Equal(t, http.StatusCreated, code, string(raw))
		var envelope aiModelEnvelope
		require.NoError(t, json.Unmarshal(raw, &envelope))
		return envelope.Data
	}
	aliceModel := create(aiAdmin, aliceProfile.ID, "gpt-4o", "alice-model")
	bobModel := create(bob, "pp_bob", "bob-private-model", "bob-model")
	for _, identity := range []*rbac.Identity{aiAdmin, nil} {
		code, raw := callAIModel(t, api.createAIModel, http.MethodPost, "/api/v1/ai-models",
			`{"provider_profile_id":"pp_bob","model":"bob-private-model","handle":"stolen"}`, identity, nil)
		require.Equal(t, http.StatusUnprocessableEntity, code, string(raw))
		require.Contains(t, string(raw), `"code":"profile_not_found"`)
	}
	for _, tc := range []struct {
		identity *rbac.Identity
		want     []string
	}{{aiAdmin, []string{aliceModel.ID}}, {bob, []string{bobModel.ID}}, {nil, []string{}}, {admin, []string{aliceModel.ID, bobModel.ID}}} {
		code, raw := callAIModel(t, api.listAIModels, http.MethodGet, "/api/v1/ai-models", "", tc.identity, nil)
		require.Equal(t, http.StatusOK, code, string(raw))
		var envelope struct {
			Data []aimodel.View `json:"data"`
		}
		require.NoError(t, json.Unmarshal(raw, &envelope))
		ids := make([]string, 0, len(envelope.Data))
		for _, model := range envelope.Data {
			ids = append(ids, model.ID)
		}
		require.ElementsMatch(t, tc.want, ids)
	}
	code, raw := callAIModel(t, api.listAIModels, http.MethodGet, "/api/v1/ai-models?provider_profile_id=pp_bob", "", aiAdmin, nil)
	require.Equal(t, http.StatusOK, code, string(raw))
	require.Contains(t, string(raw), `"data":[]`)

	vars := map[string]string{"id": bobModel.ID}
	for _, identity := range []*rbac.Identity{aiAdmin, nil} {
		for _, route := range []struct {
			handler http.HandlerFunc
			method  string
			body    string
		}{
			{api.getAIModel, http.MethodGet, ""},
			{api.patchAIModel, http.MethodPatch, `{"display_name":"stolen"}`},
			{api.deleteAIModel, http.MethodDelete, ""},
			{api.getAIModelWorkspace, http.MethodGet, ""},
			{api.retryAIModelWorkspace, http.MethodPost, ""},
		} {
			code, raw := callAIModel(t, route.handler, route.method, "/api/v1/ai-models/"+bobModel.ID, route.body, identity, vars)
			require.Equal(t, http.StatusNotFound, code, string(raw))
			require.Contains(t, string(raw), `"code":"not_found"`)
			require.NotContains(t, string(raw), "bob-private-model")
		}
	}
	stored, err := storage.NewAIModelRepo(api.db).Get(ctx, bobModel.ID)
	require.NoError(t, err)
	require.Equal(t, "bob-model", stored.DisplayName)
	require.Equal(t, "active", stored.Status)
	var workspace storage.WorkspaceRecord
	require.NoError(t, api.db.Where("id = ?", bobModel.Workspace.WorkspaceID).First(&workspace).Error)
	require.False(t, workspace.Archived)
	code, raw = callAIModel(t, api.getAIModel, http.MethodGet, "/api/v1/ai-models/"+bobModel.ID, "", admin, vars)
	require.Equal(t, http.StatusOK, code, string(raw))
	require.Contains(t, string(raw), "bob-private-model")
	code, raw = callAIModel(t, api.patchAIModel, http.MethodPatch, "/api/v1/ai-models/"+bobModel.ID, `{"display_name":"admin updated"}`, admin, vars)
	require.Equal(t, http.StatusOK, code, string(raw))
	code, raw = callAIModel(t, api.deleteAIModel, http.MethodDelete, "/api/v1/ai-models/"+bobModel.ID, "", admin, vars)
	require.Equal(t, http.StatusOK, code, string(raw))
	require.Contains(t, string(raw), `"status":"disabled"`)
}

func TestAIModelProfileAdaptersRequireOwnership(t *testing.T) {
	api, profile := seedAIModelsAPI(t)
	lookup := profileLookupAdapter{db: api.db}
	lister := modelListerAdapter{db: api.db}
	for _, scope := range []aimodel.AccessScope{aimodel.OwnerScope("bob"), aimodel.OwnerScope(""), {}} {
		_, err := lookup.GetProfile(context.Background(), profile.ID, scope)
		require.ErrorIs(t, err, aimodel.ErrProfileNotFound)
		_, err = lister.ListModels(context.Background(), profile.ID, scope)
		require.ErrorIs(t, err, aimodel.ErrProfileNotFound)
	}
	for _, scope := range []aimodel.AccessScope{aimodel.OwnerScope("alice"), aimodel.GlobalAdminScope()} {
		got, err := lookup.GetProfile(context.Background(), profile.ID, scope)
		require.NoError(t, err)
		require.Equal(t, profile.ID, got.ID)
		models, err := lister.ListModels(context.Background(), profile.ID, scope)
		require.NoError(t, err)
		require.Equal(t, []string{"gpt-4o"}, models)
	}

	// Global administration may inspect foreign profiles, but cannot bind one
	// to an admin-owned model without an explicit sharing/ownership contract.
	admin := &rbac.Identity{UserID: "root", Permissions: []string{"admin:*", "ai_model:manage"}}
	code, raw := callAIModel(t, api.createAIModel, http.MethodPost, "/api/v1/ai-models",
		`{"provider_profile_id":"`+profile.ID+`","model":"gpt-4o","handle":"admin-enabled"}`, admin, nil)
	require.Equal(t, http.StatusUnprocessableEntity, code, string(raw))
	require.Contains(t, string(raw), "profile_owner_mismatch")
}
