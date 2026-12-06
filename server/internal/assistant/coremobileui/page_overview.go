package coremobileui

import (
	"context"
	"strconv"

	"github.com/nwverse/persona/sdk/go/wire"
)

func (p *Provider) renderSessionOverview(ctx context.Context, l bool) (*wire.View, error) {
	resp, err := p.listSessionTrees(ctx, "all")
	if err != nil {
		return nil, err
	}
	return &wire.View{
		Title:        txtSessionTree.in(l),
		RefreshAfter: 60,
		Sections: []wire.Section{
			{Items: []wire.Component{
				{
					Type: wire.ComponentStatGrid,
					Key:  "overview-tree-stats",
					Stats: []wire.Stat{
						{Label: txtRunning.in(l), Value: strconv.Itoa(resp.Counts.Running), Tone: toneIfPositive(resp.Counts.Running, wire.TonePositive)},
						{Label: txtNeedsYou.in(l), Value: strconv.Itoa(resp.Counts.NeedsYou), Tone: toneIfPositive(resp.Counts.NeedsYou, wire.ToneCaution)},
						{Label: txtAttention.in(l), Value: strconv.Itoa(resp.Counts.Attention), Tone: toneIfPositive(resp.Counts.Attention, wire.ToneDanger)},
					},
				},
			}},
		},
	}, nil
}
