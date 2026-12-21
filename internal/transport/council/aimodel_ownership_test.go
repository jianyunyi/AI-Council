package council

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/aicouncil/aicouncil/internal/app/group"
	"github.com/aicouncil/aicouncil/internal/security/providerkeys"
	"github.com/aicouncil/aicouncil/internal/security/rbac"
	storage "github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestAIModelGroupPathsRespectOwnership(t *testing.T) {
	api, db := seedGroupsAPI(t)
	ctx := context.Background()
	for _, owner := range []string{"u_alice", "u_bob"} {
		require.NoError(t, db.Create(&storage.ProviderProfileRecord{
			ID: "profile-" + owner, OwnerUserID: owner, Provider: "openai", Model: owner + "-private-model",
			APIKeyCiphertext: []byte("test-ciphertext"),
		}).Error)
		require.NoError(t, storage.NewAIModelRepo(db).CreateWithWorkspace(ctx, &storage.AIModelRecord{
			ID: "model-" + owner, ProviderProfileID: "profile-" + owner, Model: owner + "-private-model",
			Handle: owner + "-model", DisplayName: owner + " private model", Status: "active", CreatedBy: owner,
		}, &storage.ModelWorkspaceRecord{WorkspaceID: "model-workspace-" + owner, RunnerWorkspaceID: "runner-" + owner, Status: "ready"}))
	}
	bobCreator := &rbac.Identity{UserID: "u_bob", Permissions: []string{"group:create"}}
	for _, tc := range []struct {
		identity *rbac.Identity
		foreign  string
	}{{groupAlice, "u_bob"}, {bobCreator, "u_alice"}} {
		code, raw := callAIModel(t, api.createGroup, http.MethodPost, "/api/v1/groups",
			`{"name":"Foreign","members":[{"member_type":"ai","ai_model_id":"model-`+tc.foreign+`"}]}`, tc.identity, nil)
		require.Equal(t, http.StatusUnprocessableEntity, code, string(raw))
		require.Contains(t, string(raw), `"code":"ai_model_not_found"`)
	}
	code, raw := callAIModel(t, api.createGroup, http.MethodPost, "/api/v1/groups",
		`{"name":"Alice group","members":[{"member_type":"user","user_id":"u_bob","group_role":"operator"},{"member_type":"ai","ai_model_id":"model-u_alice"}]}`, groupAlice, nil)
	require.Equal(t, http.StatusCreated, code, string(raw))
	var created struct {
		Data group.GroupDetail `json:"data"`
	}
	require.NoError(t, json.Unmarshal(raw, &created))
	gid := created.Data.ID
	vars := map[string]string{"id": gid}
	code, raw = callAIModel(t, api.addGroupMember, http.MethodPost, "/api/v1/groups/"+gid+"/members",
		`{"member_type":"ai","ai_model_id":"model-u_bob"}`, groupAlice, vars)
	require.Equal(t, http.StatusUnprocessableEntity, code, string(raw))
	require.Contains(t, string(raw), `"code":"ai_model_not_found"`)
	code, raw = callAIModel(t, api.resolveGroupMentions, http.MethodGet, "/api/v1/groups/"+gid+"/mention-candidates?q=u_bob-model", "", groupAlice, vars)
	require.Equal(t, http.StatusOK, code, string(raw))
	require.Contains(t, string(raw), `"items":[]`)
	code, raw = callAIModel(t, api.getGroup, http.MethodGet, "/api/v1/groups/"+gid, "", groupBob, vars)
	require.Equal(t, http.StatusOK, code, string(raw))
	require.Contains(t, string(raw), "u_alice-private-model")
	require.NotContains(t, string(raw), "u_bob-private-model")

	// Background adapters also enforce the supplied group authority. They
	// must refuse a foreign record before decrypting keys or making a call.
	_, _, err := (modelWSLookup{api: api}).ModelWorkspace(ctx, "model-u_bob", "u_alice")
	require.ErrorContains(t, err, "not_found")
	workspaceID, status, err := (modelWSLookup{api: api}).ModelWorkspace(ctx, "model-u_bob", "u_bob")
	require.NoError(t, err)
	require.Equal(t, "model-workspace-u_bob", workspaceID)
	require.Equal(t, "ready", status)
	_, err = (groupProviderAdapter{a: api}).Generate(ctx, group.InvokeRequest{OwnerID: "u_alice", AIModelID: "model-u_bob"})
	require.ErrorContains(t, err, "not_found")
	api.providerKeys, err = providerkeys.New(db, bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	_, err = (groupProviderAdapter{a: api}).GenerateForProfile(ctx, "profile-u_bob", "u_bob-private-model", group.InvokeRequest{OwnerID: "u_alice"})
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestAIModelLegacyGroupOwnerRemainsScoped(t *testing.T) {
	api, db := seedGroupsAPI(t)
	ctx := context.Background()
	for _, owner := range []string{"", "u_bob"} {
		id := "legacy"
		if owner != "" {
			id = "bob"
		}
		require.NoError(t, storage.NewAIModelRepo(db).CreateWithWorkspace(ctx, &storage.AIModelRecord{
			ID: "model-" + id, ProviderProfileID: "profile-" + id, Model: id + "-model", Handle: id + "-model",
			DisplayName: id + " model", Status: "active", CreatedBy: owner,
		}, &storage.ModelWorkspaceRecord{WorkspaceID: "workspace-" + id, Status: "ready"}))
	}
	code, raw := callAIModel(t, api.createGroup, http.MethodPost, "/api/v1/groups",
		`{"name":"Legacy","members":[{"member_type":"ai","ai_model_id":"model-legacy"}]}`, nil, nil)
	require.Equal(t, http.StatusCreated, code, string(raw))
	require.Contains(t, string(raw), "legacy-model")
	code, raw = callAIModel(t, api.createGroup, http.MethodPost, "/api/v1/groups",
		`{"name":"Foreign","members":[{"member_type":"ai","ai_model_id":"model-bob"}]}`, nil, nil)
	require.Equal(t, http.StatusUnprocessableEntity, code, string(raw))
	require.Contains(t, string(raw), `"code":"ai_model_not_found"`)
}
