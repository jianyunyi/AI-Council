package group

import (
	"context"
	"testing"

	store "github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
)

type ownedModelDirectory struct {
	models fakeModels
	owners map[string]string
}

func (d ownedModelDirectory) GetAIModel(ctx context.Context, id, ownerID string) (AIModelInfo, error) {
	owner, ok := d.owners[id]
	if !ok || owner != ownerID {
		return AIModelInfo{}, ErrDirectoryNotFound
	}
	return d.models.GetAIModel(ctx, id, ownerID)
}

func (d ownedModelDirectory) FindAIModelByHandle(ctx context.Context, handle, ownerID string) (AIModelInfo, error) {
	for id, model := range d.models {
		if model.Handle == handle {
			return d.GetAIModel(ctx, id, ownerID)
		}
	}
	return AIModelInfo{}, ErrDirectoryNotFound
}

func (d ownedModelDirectory) SearchAIModels(ctx context.Context, prefix string, limit int, ownerID string) ([]AIModelInfo, error) {
	models, err := d.models.SearchAIModels(ctx, prefix, limit, ownerID)
	if err != nil {
		return nil, err
	}
	out := []AIModelInfo{}
	for _, model := range models {
		if d.owners[model.ID] == ownerID {
			out = append(out, model)
		}
	}
	return out, nil
}

func restrictP6Models(e *p6testEnv) {
	e.svc.models = ownedModelDirectory{
		models: e.svc.models.(fakeModels),
		owners: map[string]string{"aim_1": alice.UserID, "aim_2": bob.UserID, "aim_3": alice.UserID},
	}
}

func TestGroupModelAuthorityUsesGroupOwner(t *testing.T) {
	e := newP6Env(t)
	restrictP6Models(e)
	ctx := context.Background()
	_, err := e.svc.CreateGroup(ctx, alice, CreateGroupInput{Name: "Foreign model", Members: []AddMemberInput{{MemberType: MemberAI, AIModelID: "aim_2"}}})
	require.Equal(t, "ai_model_not_found", code(err))
	g := e.mkGroup(t, nil)
	_, err = e.svc.AddMember(ctx, alice, g.ID, AddMemberInput{MemberType: MemberAI, AIModelID: "aim_2"})
	require.Equal(t, "ai_model_not_found", code(err))
	candidates, err := e.svc.ResolveMentionCandidates(ctx, alice, g.ID, "gpt")
	require.NoError(t, err)
	require.Empty(t, candidates)
	posted, err := e.svc.PostMessage(ctx, alice, g.ID, PostMessageInput{BodyMD: "@gpt-y hello", ClientMsgID: "foreign-reference"})
	require.NoError(t, err)
	require.Len(t, posted.Message.Mentions, 1)
	require.Equal(t, MentionUnknown, posted.Message.Mentions[0].Resolution)

	// A human member can dispatch the owner's explicitly bound model; the
	// provider call keeps the group's owner rather than the dispatcher's ID.
	e.prov.fn = func(_ int, req InvokeRequest) (InvokeResult, error) {
		require.Equal(t, alice.UserID, req.OwnerID)
		return InvokeResult{Content: validPlanJSON}, nil
	}
	dispatch(t, e, bob, g.ID, "@claude-x plan a change")
	e.drain(t)
	require.Equal(t, 1, e.prov.callCount())
}

func TestGroupWorkerRejectsPreviouslyBoundForeignModel(t *testing.T) {
	e := newP6Env(t)
	restrictP6Models(e)
	ctx := context.Background()
	g := e.mkGroup(t, nil)
	dispatch(t, e, alice, g.ID, "@claude-x plan a change")
	req := e.onlyRequirement(t, g.ID)
	// Emulate a foreign binding persisted by the old global directory.
	require.NoError(t, e.repo.DB().WithContext(ctx).Model(&store.GroupRequirementRecord{}).
		Where("id = ?", req.ID).Update("assignee_ai_model_id", "aim_2").Error)
	e.drain(t)
	require.Zero(t, e.prov.callCount())
	stored, err := e.reqs.GetRequirement(ctx, req.ID)
	require.NoError(t, err)
	require.Equal(t, ReqFailed, stored.State)
	require.Equal(t, FailAssigneeGone, stored.FailureCode)
}
