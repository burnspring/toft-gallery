package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// **Environment variables are synced, and the target's values win.**
//
// A migration carries the source app's variables to the target:
//
//   - A variable the source has and the target doesn't is added — a plain one
//     with its value, a sensitive one with none, because a sensitive value is
//     write-only and nobody, this console included, can read it back.
//   - A variable the console carried before and the source no longer has is
//     removed from the target.
//   - A variable both have keeps the target's value. It is never overwritten:
//     installs differ — a database address, a mail relay — and a value set on
//     the target is the target's decision. The one exception is a value that
//     is empty there, which has nothing to overwrite: a plain variable empty
//     on the target takes the source's value.
//   - A variable somebody added on the target only is left alone. That is why
//     the console remembers which names it carried (mc_links.env_names): a
//     name missing from the source is removed only if it came from there.

// syncEnv brings an existing target app's variables in line with the source's
// before a push. A failure is written to the history and does not stop the
// migration: the release is what was approved, and the variables are what
// somebody on the target can fix by hand.
func (c *Console) syncEnv(ctx context.Context, req *Request, tp *Platform, src []EnvVar, actor string) {
	ev := func(action, detail string) {
		_ = c.store.WriteEvent(ctx, Event{Action: action, ActorName: actor,
			RequestID: req.ID, SourceAppID: req.SourceAppID, TargetID: req.TargetID, Detail: detail})
	}
	tgt, err := tp.AppDetail(ctx, req.TargetAppID)
	if err != nil {
		ev("env.not_synced", "couldn’t read the app’s environment variables on the target, so they weren’t synced: "+err.Error())
		return
	}
	var carried []string
	if link, _ := c.store.FindLink(ctx, req.TargetID, req.SourceAppID); link != nil && link.EnvNames != "" {
		_ = json.Unmarshal([]byte(link.EnvNames), &carried)
	}
	set, unset, added, filled := envPlan(src, tgt.Env, carried)
	if len(set) > 0 || len(unset) > 0 {
		if err := tp.UpdateEnv(ctx, req.TargetAppID, set, unset); err != nil {
			ev("env.not_synced", "the target refused the environment variable changes, so they weren’t synced: "+err.Error())
			return
		}
		var parts []string
		if len(added) > 0 {
			parts = append(parts, "added "+strings.Join(added, ", "))
		}
		if len(filled) > 0 {
			parts = append(parts, "filled in "+strings.Join(filled, ", "))
		}
		if len(unset) > 0 {
			parts = append(parts, "removed "+strings.Join(unset, ", "))
		}
		ev("env.synced", strings.Join(parts, "; "))
	}
	c.recordEnvNames(ctx, req, src)
}

// envPlan is the sync as data: what to set, what to remove, and the names
// added and filled in, for the history. Sorted, so the history reads the same
// way every time.
func envPlan(src, tgt []EnvVar, carried []string) (set map[string]EnvSet, unset, added, filled []string) {
	set = map[string]EnvSet{}
	have := make(map[string]EnvVar, len(tgt))
	for _, v := range tgt {
		have[v.Key] = v
	}
	inSource := make(map[string]bool, len(src))
	for _, v := range src {
		inSource[v.Key] = true
		t, there := have[v.Key]
		switch {
		case !there:
			s := EnvSet{Value: ptr("")}
			if v.Sensitive {
				s.Sensitive = ptr(true)
			} else if v.Value != nil {
				s.Value = ptr(*v.Value)
			}
			set[v.Key] = s
			added = append(added, v.Key)
		case !v.Sensitive && !t.Sensitive && t.Empty() && !v.Empty():
			set[v.Key] = EnvSet{Value: ptr(*v.Value)}
			filled = append(filled, v.Key)
		}
	}
	for _, k := range carried {
		if _, there := have[k]; there && !inSource[k] {
			unset = append(unset, k)
		}
	}
	sort.Strings(added)
	sort.Strings(filled)
	sort.Strings(unset)
	return set, unset, added, filled
}

// recordEnvNames writes the source's names onto the request; the link takes
// them when the migration succeeds (afterSuccess).
func (c *Console) recordEnvNames(ctx context.Context, req *Request, src []EnvVar) {
	names := make([]string, 0, len(src))
	for _, v := range src {
		names = append(names, v.Key)
	}
	sort.Strings(names)
	b, _ := json.Marshal(names)
	req.EnvNames = string(b)
	_ = c.store.SetRequestEnvNames(ctx, req.ID, req.EnvNames)
}

// describeEnv is a created app's variables, for the history.
func describeEnv(env []EnvVar) string {
	var plain, secret []string
	for _, v := range env {
		if v.Sensitive {
			secret = append(secret, v.Key)
		} else {
			plain = append(plain, v.Key)
		}
	}
	sort.Strings(plain)
	sort.Strings(secret)
	out := fmt.Sprintf("%d environment variable(s)", len(env))
	if len(plain) > 0 {
		out += ": " + strings.Join(plain, ", ") + " with their values"
	}
	if len(secret) > 0 {
		out += "; " + strings.Join(secret, ", ") + " without — sensitive values can’t be copied, so set them on the target"
	}
	return out
}

func ptr[T any](v T) *T { return &v }
