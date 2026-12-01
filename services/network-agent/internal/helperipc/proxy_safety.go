package helperipc

// submitAuthorizedProxyRequest serializes queue admission, and a new plane's publication, against
// safety transitions: a containment either sees the published plane and closes it, or the request is
// refused. Lock order: safety, then release barriers, then the plane. safety.mu is never held across
// a socket, a dial or kernel work.
func (l *LabLifecycle) submitAuthorizedProxyRequest(
	state *profileTunnelState,
	plane *proxyPlane,
	r *proxyRequest,
	publish bool,
) (bool, error) {
	if state == nil || plane == nil || r == nil {
		return false, errLabInvalid
	}

	l.safety.mu.RLock()
	defer l.safety.mu.RUnlock()

	if l.safety.closed || l.safety.blocked || l.safety.ownershipLost {
		return false, errLabAuthorization
	}

	submitted, err := l.proxyReleases.submit(plane, r)
	if err != nil || !submitted {
		return submitted, err
	}

	if publish {
		state.proxyPlane.Store(plane)
	}

	return true, nil
}
