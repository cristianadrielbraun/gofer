package mail

import (
	"cmp"
	"slices"
)

// UserIMAPCapacity is how busy background mail work is against its limits,
// for the console's System health page: sync workers and the syncs waiting
// for one, and the folders watched in real time (IDLE). Servers are mail
// server host names only, the busiest first.
type UserIMAPCapacity struct {
	// Started is set once background work runs; before that the limits
	// aren't the configured ones yet.
	Started        bool
	Workers        int
	WorkersBusy    int
	Waiting        int
	PerServerLimit int
	SyncServers    []ServerLoad

	IdleHeld           int
	IdleLimit          int
	IdlePerServerLimit int
	IdleServers        []ServerLoad
}

// ServerLoad is one mail server's share: Busy is what's in use there, and
// Waiting the syncs waiting for a turn on it.
type ServerLoad struct {
	Host    string
	Busy    int
	Waiting int
}

// capacityServers is how many of the busiest servers a capacity snapshot
// names.
const capacityServers = 3

// Capacity reads how busy background mail work is. It only takes the lock
// and counts; it never touches a store or a server.
func (s *UserIMAP) Capacity() UserIMAPCapacity {
	if s == nil {
		return UserIMAPCapacity{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	capacity := UserIMAPCapacity{
		Started:            s.background,
		Workers:            s.workerLimit,
		Waiting:            len(s.queue) + len(s.queueOnline),
		PerServerLimit:     s.maxPerServer,
		IdleHeld:           s.idleCount,
		IdleLimit:          s.backgroundOptions.MaxIdleWatchers,
		IdlePerServerLimit: s.maxIdlePerServer,
	}
	if capacity.PerServerLimit <= 0 {
		capacity.PerServerLimit = defaultSyncsPerServer
	}
	for _, state := range s.queued {
		if state.running {
			capacity.WorkersBusy++
		}
	}
	for host, slot := range s.serverSlots {
		busy := len(slot.tokens)
		capacity.SyncServers = append(capacity.SyncServers, ServerLoad{Host: host, Busy: busy, Waiting: max(slot.refs-busy, 0)})
	}
	for host, held := range s.idleByHost {
		capacity.IdleServers = append(capacity.IdleServers, ServerLoad{Host: host, Busy: held})
	}
	capacity.SyncServers = busiestServers(capacity.SyncServers)
	capacity.IdleServers = busiestServers(capacity.IdleServers)
	return capacity
}

// busiestServers keeps the capacityServers busiest servers, by what's in
// use and then waiting, and by name when they're as busy.
func busiestServers(servers []ServerLoad) []ServerLoad {
	slices.SortFunc(servers, func(a, b ServerLoad) int {
		return cmp.Or(cmp.Compare(b.Busy+b.Waiting, a.Busy+a.Waiting), cmp.Compare(a.Host, b.Host))
	})
	return servers[:min(len(servers), capacityServers)]
}
