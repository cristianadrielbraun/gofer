package mail

import (
	"reflect"
	"testing"
)

// Capacity counts busy workers, waiting syncs and real-time folders against
// their limits, and names the busiest mail servers, at most three.
func TestUserIMAPCapacity(t *testing.T) {
	s := &UserIMAP{
		queue: make(chan userIMAPJob, 8), queueOnline: make(chan userIMAPJob, 8),
		queued:      map[string]*userIMAPQueueState{"a1": {running: true}, "a2": {running: true}, "a3": {}, "a4": {}},
		serverSlots: map[string]*serverSlot{}, idleByHost: map[string]int{},
		workerLimit: 16, maxPerServer: 8, maxIdlePerServer: 256, background: true,
		backgroundOptions: UserIMAPBackgroundOptions{MaxIdleWatchers: 1024},
	}
	s.queue <- userIMAPJob{owner: "nora", account: "a3"}
	s.queueOnline <- userIMAPJob{owner: "omar", account: "a4"}
	for host, load := range map[string][2]int{"imap.example.test": {2, 3}, "mail.example.org": {1, 0}, "imap.example.net": {1, 1}, "quiet.example.com": {0, 1}} {
		slot := &serverSlot{tokens: make(chan struct{}, 8), refs: load[0] + load[1]}
		for range load[0] {
			slot.tokens <- struct{}{}
		}
		s.serverSlots[host] = slot
	}
	s.idleCount = 5
	s.idleByHost = map[string]int{"imap.example.test": 3, "imap.example.net": 2}

	got := s.Capacity()
	want := UserIMAPCapacity{
		Started: true, Workers: 16, WorkersBusy: 2, Waiting: 2, PerServerLimit: 8,
		SyncServers: []ServerLoad{{Host: "imap.example.test", Busy: 2, Waiting: 3}, {Host: "imap.example.net", Busy: 1, Waiting: 1}, {Host: "mail.example.org", Busy: 1}},
		IdleHeld:    5, IdleLimit: 1024, IdlePerServerLimit: 256,
		IdleServers: []ServerLoad{{Host: "imap.example.test", Busy: 3}, {Host: "imap.example.net", Busy: 2}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("capacity = %+v\nwant       %+v", got, want)
	}
	if (*UserIMAP)(nil).Capacity().Started {
		t.Fatal("no worker is started")
	}
}
