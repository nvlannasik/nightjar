package hosts

// attachLowest gives every card the week of lowest free memory read for its id; a card with none keeps its empty list.
func attachLowest(m *Model, lowest map[string][]*int) {
	for _, cards := range append([][]Card{m.Standalone}, groupCards(m.Clusters)...) {
		for i := range cards {
			if l, ok := lowest[cards[i].ID]; ok {
				cards[i].Lowest7d = l
			}
		}
	}
}

func groupCards(gs []Group) [][]Card {
	out := make([][]Card, len(gs))
	for i := range gs {
		out[i] = gs[i].Cards
	}
	return out
}
