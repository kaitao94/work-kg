package today

import (
	"sort"
	"strings"

	"github.com/kaitao94/work-kg/people"
)

// 人员动态的阈值。
const (
	NewPersonMinHits = 2  // 不在名单的人：条目提到次数 + 所在活跃群数 ≥ 这个值才列
	MaxNewPeople     = 15 // 最多列几个新人员
	TopKnown         = 6  // 名单内互动 Top 几
)

// PeopleInput 是人员动态的输入。
type PeopleInput struct {
	Items     []ChatItem          // 近 7 天聊天条目
	Members   map[string][]string // chat_id → 成员姓名
	Match     people.Matcher
	Me        string            // 本人 person id
	Names     map[string]string // person id → 显示名
	GroupName map[string]string // chat_id → 群名
}

// PeopleDynamics 算两件事：
//   - 新人员：飞书上出现、people.yaml 对不上的人（条目「相关人」里提到的次数 + 所在近 7 天活跃群数 ≥ NewPersonMinHits）
//   - 名单内互动 Top：近 7 天条目 MENTIONS 到的人（含依据消息的发言人）按条目数排
//
// 「互动」= 抽取条目里出现的次数，不是消息条数（不存聊天原文，拿不到消息级计数）。
func PeopleDynamics(in PeopleInput) (newPeople, top []PersonStat, evidence map[string][]string) {
	isMe := func(name string) bool {
		name = strings.TrimSpace(name)
		return name == "" || name == "我" || (in.Me != "" && in.Match.Match(name) == in.Me)
	}
	mentions := map[string]int{}
	evidence = map[string][]string{}
	known := map[string]int{}
	for _, it := range in.Items {
		seen := map[string]bool{}
		for _, n := range it.People {
			if isMe(n) || seen[n] {
				continue
			}
			seen[n] = true
			if in.Match.Match(n) == "" {
				mentions[n]++
				if len(evidence[n]) < 3 {
					evidence[n] = append(evidence[n], Trunc(it.Text, 60))
				}
			}
		}
		seenID := map[string]bool{}
		for _, id := range it.PersonIDs {
			if id != in.Me && !seenID[id] {
				seenID[id] = true
				known[id]++
			}
		}
	}
	groups := map[string]map[string]bool{}
	for chatID, ms := range in.Members {
		g := in.GroupName[chatID]
		if g == "" {
			g = chatID
		}
		for _, n := range ms {
			if isMe(n) || in.Match.Match(n) != "" {
				continue
			}
			if groups[n] == nil {
				groups[n] = map[string]bool{}
			}
			groups[n][g] = true
		}
	}
	cands := map[string]bool{}
	for n := range mentions {
		cands[n] = true
	}
	for n := range groups {
		cands[n] = true
	}
	for n := range cands {
		if mentions[n]+len(groups[n]) < NewPersonMinHits {
			continue
		}
		var gs []string
		for g := range groups[n] {
			gs = append(gs, g)
		}
		sort.Strings(gs)
		newPeople = append(newPeople, PersonStat{Name: n, Groups: gs, Mentions: mentions[n]})
	}
	sort.Slice(newPeople, func(i, j int) bool {
		a, b := newPeople[i], newPeople[j]
		if a.Mentions+len(a.Groups) != b.Mentions+len(b.Groups) {
			return a.Mentions+len(a.Groups) > b.Mentions+len(b.Groups)
		}
		return a.Name < b.Name
	})
	if len(newPeople) > MaxNewPeople {
		newPeople = newPeople[:MaxNewPeople]
	}
	keep := map[string]bool{}
	for _, p := range newPeople {
		keep[p.Name] = true
	}
	for n := range evidence {
		if !keep[n] {
			delete(evidence, n)
		}
	}
	for id, n := range known {
		name := in.Names[id]
		if name == "" {
			name = id
		}
		top = append(top, PersonStat{Name: name, ID: id, Mentions: n})
	}
	sort.Slice(top, func(i, j int) bool {
		if top[i].Mentions != top[j].Mentions {
			return top[i].Mentions > top[j].Mentions
		}
		return top[i].ID < top[j].ID
	})
	if len(top) > TopKnown {
		top = top[:TopKnown]
	}
	return newPeople, top, evidence
}
