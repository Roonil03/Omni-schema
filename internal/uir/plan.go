package uir

import (
	"strconv"
	"strings"
	"sync"
)

type FieldMapping struct {
	SourceKey string
	TargetKey string
	Target    *Node
}

type TransformationPlan struct {
	Key        string
	SourceName string
	TargetName string
	Target     *Node
	Options    ProjectOptions
}

const maxCachedPlans = 512

var planCache = struct {
	sync.Mutex
	entries map[string]*TransformationPlan
}{entries: make(map[string]*TransformationPlan)}

func PlanCacheKey(sourceSchema, sourceType, targetSchema, targetType, sourceVer, targetVer string) string {
	// Encode the tuple, not a delimiter-separated string: schema and type names
	// may themselves contain delimiters and must not impersonate another key.
	var key strings.Builder
	for _, field := range []string{sourceSchema, sourceType, targetSchema, targetType, sourceVer, targetVer} {
		key.WriteString(strconv.Itoa(len(field)))
		key.WriteByte(':')
		key.WriteString(field)
	}
	return key.String()
}

func CompilePlan(source, target *Node, opts ProjectOptions) *TransformationPlan {
	plan := &TransformationPlan{Options: opts, Target: target}
	if source != nil {
		plan.SourceName = source.Key
	}
	if target != nil {
		plan.TargetName = target.Key
	}
	plan.Key = plan.SourceName + "->" + plan.TargetName
	return plan
}

func GetOrCompilePlan(key string, source, target *Node, opts ProjectOptions) *TransformationPlan {
	if key == "" {
		return CompilePlan(source, target, opts)
	}
	planCache.Lock()
	defer planCache.Unlock()
	if cached, ok := planCache.entries[key]; ok {
		// Return a copy with the caller's options; reports and policies are not
		// reusable state. In particular, never retain the first request's report.
		plan := *cached
		plan.Options = opts
		return &plan
	}
	plan := CompilePlan(source, target, opts)
	plan.Key = key
	// Request-controlled type combinations must not grow this cache indefinitely.
	if len(planCache.entries) >= maxCachedPlans {
		clear(planCache.entries)
	}
	cached := *plan
	cached.Options = ProjectOptions{}
	planCache.entries[key] = &cached
	return plan
}

func ApplyPlan(data *Node, plan *TransformationPlan) (*Node, error) {
	if plan == nil || plan.Target == nil {
		return data, nil
	}
	return Project(data, plan.Target, plan.Options)
}
