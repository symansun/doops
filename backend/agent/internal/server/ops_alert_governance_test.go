package server

import (
	"path/filepath"
	"testing"
	"time"
)

func TestOpsAlertGovernanceStoreSilenceAckAndPersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ops_alert_governance.json")
	store := newOpsAlertGovernanceStore(path)
	now := time.Now().UnixMilli()

	// Create scoped silence for cluster=zheyin, instance=admin (2 hours).
	sil, err := store.CreateSilence(alertSilenceRecord{
		ID:          "sil_1",
		Cluster:     "zheyin",
		Instance:    "admin",
		Reason:      "演出现场重保静默",
		CreatedBy:   "admin",
		CreatedAtMs: now,
		EndsAtMs:    now + 2*60*60*1000,
	}, now)
	if err != nil {
		t.Fatalf("CreateSilence: %v", err)
	}
	if _, ok := store.IsSilenced(now+1000, alertSilenceMatch{Cluster: "zheyin", Instance: "admin", AssetID: "host-1"}); !ok {
		t.Fatal("expected matching target to be silenced")
	}
	if _, ok := store.IsSilenced(now+1000, alertSilenceMatch{Cluster: "hdu", Instance: "node-121"}); ok {
		t.Fatal("expected unrelated cluster not to be silenced")
	}
	if _, ok := store.IsSilenced(now+3*60*60*1000, alertSilenceMatch{Cluster: "zheyin", Instance: "admin"}); ok {
		t.Fatal("expected expired silence not to match")
	}

	// Ack an alert and verify persistence across store reload.
	if _, err := store.AckAlert(alertAckRecord{
		AlertKey:    "run:sched-1",
		Note:        "正在处理时钟同步",
		AckedBy:     "ops-1",
		AckedAtMs:   now,
		ExpiresAtMs: now + 60*60*1000,
	}, now); err != nil {
		t.Fatalf("AckAlert: %v", err)
	}

	reloaded := newOpsAlertGovernanceStore(path)
	snap := reloaded.Snapshot(now + 1000)
	if len(snap.Silences) != 1 || snap.Silences[0].ID != sil.ID {
		t.Fatalf("expected 1 persisted silence, got %+v", snap.Silences)
	}
	if len(snap.Acks) != 1 || snap.Acks[0].AlertKey != "run:sched-1" || snap.Acks[0].AckedBy != "ops-1" {
		t.Fatalf("expected 1 persisted ack, got %+v", snap.Acks)
	}

	// Delete silence and unack.
	if deleted, err := reloaded.DeleteSilence(sil.ID, now+2000); err != nil || !deleted {
		t.Fatalf("DeleteSilence: deleted=%v err=%v", deleted, err)
	}
	if deleted, err := reloaded.UnackAlert("run:sched-1", now+2000); err != nil || !deleted {
		t.Fatalf("UnackAlert: deleted=%v err=%v", deleted, err)
	}
	empty := reloaded.Snapshot(now + 3000)
	if len(empty.Silences) != 0 || len(empty.Acks) != 0 {
		t.Fatalf("expected empty governance snapshot after delete/unack, got %+v", empty)
	}
}

func TestOpsAlertSilenceSuppressor(t *testing.T) {
	store := newOpsAlertGovernanceStore("")
	now := time.Now().UnixMilli()
	if _, err := store.CreateSilence(alertSilenceRecord{
		ID:          "sil_sched",
		ScheduleID:  "sched-k8s",
		Reason:      "夜间维护窗口",
		CreatedBy:   "admin",
		CreatedAtMs: now,
		EndsAtMs:    now + 60*60*1000,
	}, now); err != nil {
		t.Fatalf("CreateSilence: %v", err)
	}
	suppress := makeAlertSilenceSuppressor(store)

	if ok, id := suppress(&webhookDeliveryJob{
		EventType: "inspection.run.finished",
		Body:      []byte(`{"data":{"schedule_id":"sched-k8s","status":"critical"}}`),
	}); !ok || id != "sil_sched" {
		t.Fatalf("expected critical schedule webhook to be suppressed, got ok=%v id=%q", ok, id)
	}
	if ok, _ := suppress(&webhookDeliveryJob{
		EventType: "monitor.alert.resolved",
		Body:      []byte(`{"data":{"schedule_id":"sched-k8s","status":"success"}}`),
	}); ok {
		t.Fatal("expected resolved recovery notification never to be suppressed")
	}
	if ok, _ := suppress(&webhookDeliveryJob{
		EventType: "inspection.run.finished",
		Body:      []byte(`{"data":{"schedule_id":"sched-other","status":"critical"}}`),
	}); ok {
		t.Fatal("expected unrelated schedule not to be suppressed")
	}
}
