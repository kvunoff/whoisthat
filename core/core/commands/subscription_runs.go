package cmd

import (
	"context"
	"sync"
	"sync/atomic"

	"whoisthat-core/structs"
)

type subscriptionRun struct {
	cancel    context.CancelFunc
	cancelled atomic.Bool
}

var subscriptionRuns = struct {
	sync.Mutex
	m map[int]*subscriptionRun
}{m: make(map[int]*subscriptionRun)}

func registerSubscriptionRun(groupID int, cancel context.CancelFunc) *subscriptionRun {
	run := &subscriptionRun{cancel: cancel}
	subscriptionRuns.Lock()
	subscriptionRuns.m[groupID] = run
	subscriptionRuns.Unlock()
	return run
}

func unregisterSubscriptionRun(groupID int, run *subscriptionRun) {
	subscriptionRuns.Lock()
	if subscriptionRuns.m[groupID] == run {
		delete(subscriptionRuns.m, groupID)
	}
	subscriptionRuns.Unlock()
}

func cancelSubscriptionRun(groupID int) bool {
	subscriptionRuns.Lock()
	run := subscriptionRuns.m[groupID]
	subscriptionRuns.Unlock()
	if run == nil {
		return false
	}
	run.cancelled.Store(true)
	run.cancel()
	return true
}

func (cmd *Cmd) CancelSubscription(data structs.CancelSubscriptionData) {
	if !cancelSubscriptionRun(data.GroupId) {
		cmd.warn("cancel-subscription-failed", "No active subscription import")
	}
}
