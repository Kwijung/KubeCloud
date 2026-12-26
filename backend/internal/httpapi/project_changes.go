package httpapi

import "sync"

// projectChanges keeps the deletion of a project apart from the requests that change something in it. One that is
// under way may be about to make a VM or a disk in the cluster. The API runs as a single replica, so counting in the
// process is enough.
type projectChanges struct {
	mu       sync.Mutex
	running  map[string]int
	deleting map[string]bool
}

// begin is for a change in a project. It returns what to call at its end, or false while the project is being deleted.
func (c *projectChanges) begin(projectID string) (func(), bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deleting[projectID] {
		return nil, false
	}
	if c.running == nil {
		c.running = map[string]int{}
	}
	c.running[projectID]++
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.running[projectID]--; c.running[projectID] == 0 {
			delete(c.running, projectID)
		}
	}, true
}

// beginDelete is for deleting a project. It returns false while something in it is being changed.
func (c *projectChanges) beginDelete(projectID string) (func(), bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running[projectID] > 0 || c.deleting[projectID] {
		return nil, false
	}
	if c.deleting == nil {
		c.deleting = map[string]bool{}
	}
	c.deleting[projectID] = true
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.deleting, projectID)
	}, true
}
