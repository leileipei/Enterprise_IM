package policystore

import (
	"errors"
	"testing"
	"time"

	"github.com/leileipei/Enterprise_IM/internal/filedownload"
	"github.com/leileipei/Enterprise_IM/internal/files"
	"github.com/leileipei/Enterprise_IM/internal/policy"
)

// The loader rejects non-ready metadata before evaluation; this pins the
// evaluator's own gate with otherwise-valid evidence, so the state branch —
// not a later check — is what denies each non-ready state. The ready case
// must fall through to success, proving the gate never misfires on it.
func TestFileVisibilityStateGate(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	actor := policy.Membership{ID: "actor-m", TenantID: "tenant", OrganizationID: "org", LegalEntityID: "legal", AccountStatus: "active", Status: "active", EffectiveFrom: now.Add(-time.Hour)}
	peer := policy.Membership{ID: "peer-m", TenantID: "tenant", OrganizationID: "org", LegalEntityID: "legal", AccountStatus: "active", Status: "active", EffectiveFrom: now.Add(-time.Hour)}
	facts := func(state files.State) fileVisibilityFacts {
		return fileVisibilityFacts{
			metadata:  files.Metadata{State: state},
			messageID: "message",
			seq:       1,
			actor:     actor,
			uploader:  peer,
			scope:     historyReadContext{Actor: actor, Retention: 24 * time.Hour},
			batch: historyReadBatch{
				Page:   MessagePage{Messages: []PulledMessage{{Seq: 1, ServerTime: now.Add(-time.Minute)}}},
				Direct: []historicalPair{{reader: actor, peer: peer}},
			},
			version:       1,
			accepted:      now.Add(-time.Minute),
			days:          30,
			bodyRetention: 24 * time.Hour,
		}
	}
	if _, _, _, err := evaluateFileVisibility(facts(files.StateReady), now); err != nil {
		t.Fatalf("ready state must fall through to success, got %v", err)
	}
	for _, state := range []files.State{files.StateAllocated, files.StateUploaded, files.StateScanning, files.StateScanFailed, files.StateRejected, files.StateDeletePending, files.StateDeleted} {
		if _, _, _, err := evaluateFileVisibility(facts(state), now); !errors.Is(err, filedownload.ErrNotFound) {
			t.Fatalf("state=%s err=%v, want ErrNotFound", state, err)
		}
	}
}