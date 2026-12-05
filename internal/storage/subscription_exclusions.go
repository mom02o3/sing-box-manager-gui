package storage

import "strings"

func (s *JSONStore) GetSubscriptionExclusions() []SubscriptionExclusion {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.data.SubscriptionExclusions)
}

func (d *AppData) SubscriptionExclusion(id string) *SubscriptionExclusion {
	if id == "" {
		return nil
	}
	for i := range d.SubscriptionExclusions {
		if d.SubscriptionExclusions[i].ID == id {
			return &d.SubscriptionExclusions[i]
		}
	}
	return nil
}

func (p *SubscriptionExclusion) Match(tag string) string {
	if p == nil {
		return ""
	}
	tag = strings.ToLower(tag)
	for _, keyword := range p.Keywords {
		if keyword != "" && strings.Contains(tag, strings.ToLower(keyword)) {
			return keyword
		}
	}
	return ""
}

// EnabledNodes is the node pool shared by configuration generation and node listings.
func (d *AppData) EnabledNodes() []Node {
	var nodes []Node
	for _, sub := range d.Subscriptions {
		if !sub.Enabled {
			continue
		}
		exclusion := d.SubscriptionExclusion(sub.ExclusionID)
		for _, node := range sub.Nodes {
			if exclusion.Match(node.Tag) == "" {
				node.SubscriptionID = sub.ID
				nodes = append(nodes, node)
			}
		}
	}
	for _, node := range d.ManualNodes {
		if node.Enabled {
			nodes = append(nodes, node.Node)
		}
	}
	return nodes
}
