package drift

import (
	"fmt"
	"reflect"
	"slices"
)

// Change is what a pull request changes in the rules of an environment.
type Change struct {
	// Keep and Delegate are true when the pull request changes that list.
	Keep, Delegate bool
	// Added are the records of the entries that the head has and the base has not.
	Added []Record
}

// Compare returns the change from the rules at the base of a pull request to the rules at
// its head.
func Compare(base, head Rules) Change {
	change := Change{Keep: !reflect.DeepEqual(base.Keep, head.Keep),
		Delegate: !reflect.DeepEqual(base.Delegate, head.Delegate)}
	for _, k := range head.Keep {
		if !slices.ContainsFunc(base.Keep, func(b Kept) bool { return reflect.DeepEqual(b, k) }) {
			change.Added = append(change.Added, k.Record)
		}
	}
	for _, d := range head.Delegate {
		if !slices.ContainsFunc(base.Delegate, func(b Delegation) bool {
			return reflect.DeepEqual(b, d)
		}) {
			change.Added = append(change.Added, d.Record)
		}
	}
	return change
}

// Changed reports whether the pull request changes the rules.
func (c Change) Changed() bool { return c.Keep || c.Delegate }

// Floor returns the lowest tier of a pull request with this change, and the rule that sets
// it: T3 for a change of the delegations, which hands a part of the environment to another
// owner or takes it back, like a change of who can do what; T2 for a change of the kept
// labels, a normal change of the code. A pull request that does not change the rules has no
// floor: the tier and the rule are empty.
func (c Change) Floor() (tier, rule string) {
	switch {
	case c.Delegate:
		return "T3", "delegation-change"
	case c.Keep:
		return "T2", "kept-change"
	}
	return "", ""
}

// CheckAdded refuses an added entry that does not name the work item of the pull request:
// the approvers of that work item are the approvers of the entry. workItems are that work
// item first and then each work item that it runs again, which named the entry before.
func (c Change) CheckAdded(workItems ...string) error {
	for _, rec := range c.Added {
		if !slices.Contains(workItems, rec.WorkItem) {
			return fmt.Errorf("%w: an entry that this pull request adds names the work item "+
				"%q: set its work_item to %s, the work item that approves it", ErrInvalid,
				rec.WorkItem, workItems[0])
		}
	}
	return nil
}
