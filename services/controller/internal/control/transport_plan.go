package control

import "errors"

const (
	TransportKindDirect = "direct"
	TransportKindRelay  = "relay"

	TransportAdapterDirect   = TransportDirect
	TransportAdapterWSTunnel = "wstunnel"
)

var ErrTransportNotEnabled = errors.New("transport is not enabled")

type HopTransport struct {
	Kind    string
	Adapter string
}

func directHopTransport() HopTransport {
	return HopTransport{Kind: TransportKindDirect, Adapter: TransportAdapterDirect}
}

func (h HopTransport) IsDirect() bool {
	return h == directHopTransport()
}

func (h HopTransport) validate() error {
	switch h.Kind {
	case TransportKindDirect:
		if h.Adapter != TransportAdapterDirect {
			return ErrValidation
		}
	case TransportKindRelay:
		if h.Adapter != TransportAdapterWSTunnel {
			return ErrValidation
		}
	default:
		return ErrValidation
	}
	return nil
}

type TransportPlan struct {
	Topology         string
	Entry            HopTransport
	Exit             HopTransport
	ProviderMultiHop bool
}

func (p TransportPlan) Validate() error {
	if err := p.Entry.validate(); err != nil {
		return err
	}

	switch p.Topology {
	case TopologySingleHop:
		if p.Exit != (HopTransport{}) {
			return ErrValidation
		}
	case TopologyDoubleHop:
		if p.ProviderMultiHop {
			return ErrValidation
		}
		if err := p.Exit.validate(); err != nil {
			return err
		}
		if !p.Exit.IsDirect() {
			return ErrValidation
		}
	default:
		return ErrValidation
	}

	if p.ProviderMultiHop && !p.Entry.IsDirect() {
		return ErrValidation
	}
	return nil
}

func (p TransportPlan) RequireDirect() error {
	if err := p.Validate(); err != nil {
		return err
	}
	if !p.Entry.IsDirect() {
		return ErrTransportNotEnabled
	}
	if p.Topology == TopologyDoubleHop && !p.Exit.IsDirect() {
		return ErrTransportNotEnabled
	}
	return nil
}

func (r RouteDefinition) TransportPlan() (TransportPlan, error) {
	if r == (RouteDefinition{}) {
		return TransportPlan{Topology: TopologySingleHop, Entry: directHopTransport()}, nil
	}
	if err := r.validate(); err != nil {
		return TransportPlan{}, err
	}

	plan := TransportPlan{Topology: r.Topology, Entry: directHopTransport(), ProviderMultiHop: r.ProviderMultiHop}
	if r.Topology == TopologyDoubleHop {
		plan.Exit = directHopTransport()
	}
	return plan, plan.RequireDirect()
}
