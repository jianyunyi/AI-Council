package council

import (
	"net/http"
	"testing"

	storage "github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
)

func TestRejectDoesNotOverwriteCrossInstanceExecutingState(t *testing.T) {
	a, id := seedRejectableTask(t)
	// Simulate another API instance advancing durable state while this
	// instance still has the old AWAITING_APPROVAL cache entry.
	require.NoError(t, a.db.Model(&storage.TaskRecord{}).Where("id = ?", id).Update("state", "EXECUTING").Error)

	rec := callReject(t, a, id, `{"reason":"reject late result","category":"unsafe","plan_version":2}`)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())

	var stored storage.TaskRecord
	require.NoError(t, a.db.First(&stored, "id = ?", id).Error)
	require.Equal(t, "EXECUTING", stored.State)
	rows, err := storage.NewRejectionRepository(a.db).ListByTask(t.Context(), id, 10)
	require.NoError(t, err)
	require.Empty(t, rows)
}
