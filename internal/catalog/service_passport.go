package catalog

import "sort"

// MergePatch накладывает правку на паспорт. Auto-строки остаются.
// Имя env, которое уже есть у auto, возвращает ErrEnvTaken и паспорт не меняет.
func MergePatch(current Passport, patch Patch) (Passport, error) {
	next := current
	next.Aliases = append([]string{}, current.Aliases...)
	next.LogGroups = append([]LogGroup{}, current.LogGroups...)
	next.Links = append([]Link{}, current.Links...)
	next.KeyEnv = append([]KeyEnv{}, current.KeyEnv...)
	next.Stack = append([]StackItem{}, current.Stack...)
	next.Databases = append([]Database{}, current.Databases...)
	next.Brokers = append([]Broker{}, current.Brokers...)
	if patch.Team != nil {
		next.Team = *patch.Team
	}
	if patch.Description != nil {
		next.Description = *patch.Description
	}
	if patch.TargetBranch != nil {
		next.TargetBranch = *patch.TargetBranch
		next.TargetBranchSource = BranchExplicit
	}
	if patch.Aliases != nil {
		next.Aliases = dropOwnName(current.Name, *patch.Aliases)
	}
	if patch.LogGroups != nil {
		next.LogGroups = append(keepLogs(next.LogGroups, false), (*patch.LogGroups)...)
	}
	if patch.Links != nil {
		next.Links = append(keepLinks(next.Links, false), (*patch.Links)...)
	}
	if patch.KeyEnv != nil {
		kept, taken := keepEnv(next.KeyEnv)
		for _, item := range *patch.KeyEnv {
			if _, ok := taken[item.Name]; ok {
				return Passport{}, ErrEnvTaken
			}
		}
		next.KeyEnv = append(kept, (*patch.KeyEnv)...)
	}
	return next, nil
}

func buildPatch(in PatchInput) (Patch, error) {
	out := Patch{Team: in.Team, Description: in.Description}
	if in.TargetBranch != nil {
		branch, source, err := branchOf(*in.TargetBranch)
		if err != nil || source != BranchExplicit {
			return Patch{}, invalid("target_branch")
		}
		out.TargetBranch = &branch
	}
	if in.Aliases != nil {
		aliases, err := cleanAliases("", *in.Aliases)
		if err != nil {
			return Patch{}, err
		}
		out.Aliases = &aliases
	}
	if in.LogGroups != nil {
		groups, err := manualLogs(*in.LogGroups)
		if err != nil {
			return Patch{}, err
		}
		out.LogGroups = &groups
	}
	if in.Links != nil {
		links, err := manualLinks(*in.Links)
		if err != nil {
			return Patch{}, err
		}
		out.Links = &links
	}
	if in.KeyEnv != nil {
		envs, err := manualEnv(*in.KeyEnv)
		if err != nil {
			return Patch{}, err
		}
		out.KeyEnv = &envs
	}
	return out, nil
}

func dropOwnName(name string, aliases []string) []string {
	out := []string{}
	for _, alias := range aliases {
		if alias == name {
			continue
		}
		out = append(out, alias)
	}
	return out
}

func keepLogs(items []LogGroup, manual bool) []LogGroup {
	out := []LogGroup{}
	for _, item := range items {
		if (item.Source == OriginManual) == manual {
			out = append(out, item)
		}
	}
	return out
}

func keepLinks(items []Link, manual bool) []Link {
	out := []Link{}
	for _, item := range items {
		if (item.Source == OriginManual) == manual {
			out = append(out, item)
		}
	}
	return out
}

func keepEnv(items []KeyEnv) ([]KeyEnv, map[string]struct{}) {
	out := []KeyEnv{}
	taken := map[string]struct{}{}
	for _, item := range items {
		if item.Source == OriginManual {
			continue
		}
		out = append(out, item)
		taken[item.Name] = struct{}{}
	}
	return out, taken
}

func normalizePassport(in Passport) Passport {
	out := in
	out.Aliases = sortedStrings(in.Aliases)
	out.Stack = append([]StackItem{}, in.Stack...)
	sort.Slice(out.Stack, func(i, j int) bool {
		return out.Stack[i].Name < out.Stack[j].Name
	})
	out.Databases = append([]Database{}, in.Databases...)
	sort.Slice(out.Databases, func(i, j int) bool {
		if out.Databases[i].Engine != out.Databases[j].Engine {
			return out.Databases[i].Engine < out.Databases[j].Engine
		}
		return out.Databases[i].Name < out.Databases[j].Name
	})
	out.Brokers = append([]Broker{}, in.Brokers...)
	sort.Slice(out.Brokers, func(i, j int) bool {
		if out.Brokers[i].Kind != out.Brokers[j].Kind {
			return kindRank(out.Brokers[i].Kind) < kindRank(out.Brokers[j].Kind)
		}
		return out.Brokers[i].Name < out.Brokers[j].Name
	})
	out.LogGroups = append([]LogGroup{}, in.LogGroups...)
	sort.Slice(out.LogGroups, func(i, j int) bool {
		if out.LogGroups[i].Source != out.LogGroups[j].Source {
			return sourceRank(out.LogGroups[i].Source) < sourceRank(out.LogGroups[j].Source)
		}
		if out.LogGroups[i].System != out.LogGroups[j].System {
			return out.LogGroups[i].System < out.LogGroups[j].System
		}
		return out.LogGroups[i].Selector < out.LogGroups[j].Selector
	})
	out.Links = append([]Link{}, in.Links...)
	sort.Slice(out.Links, func(i, j int) bool {
		if out.Links[i].Source != out.Links[j].Source {
			return sourceRank(out.Links[i].Source) < sourceRank(out.Links[j].Source)
		}
		if out.Links[i].Kind != out.Links[j].Kind {
			return kindRank(out.Links[i].Kind) < kindRank(out.Links[j].Kind)
		}
		if out.Links[i].URL != out.Links[j].URL {
			return out.Links[i].URL < out.Links[j].URL
		}
		return out.Links[i].Title < out.Links[j].Title
	})
	out.KeyEnv = append([]KeyEnv{}, in.KeyEnv...)
	sort.Slice(out.KeyEnv, func(i, j int) bool {
		if out.KeyEnv[i].Source != out.KeyEnv[j].Source {
			return sourceRank(out.KeyEnv[i].Source) < sourceRank(out.KeyEnv[j].Source)
		}
		return out.KeyEnv[i].Name < out.KeyEnv[j].Name
	})
	return out
}

func sortedStrings(items []string) []string {
	out := append([]string{}, items...)
	sort.Strings(out)
	return out
}

func sourceRank(source string) int {
	if source == OriginManual {
		return 0
	}
	return 1
}

func kindRank(kind string) int {
	switch kind {
	case "swagger":
		return 0
	case "grafana":
		return 1
	case "kibana":
		return 2
	case "readme":
		return 3
	case "repo":
		return 4
	case "queue":
		return 5
	case "topic":
		return 6
	case "other":
		return 7
	default:
		return 8
	}
}
