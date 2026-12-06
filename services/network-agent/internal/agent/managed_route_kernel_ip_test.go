package agent

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// The fake's "ip": namespaces, links moving between them, and the readbacks the backend parses.

func (k *routeKernel) find(ns, name string) *routeLink {
	for _, link := range k.links {
		if link.ns == ns && link.name == name {
			return link
		}
	}

	return nil
}

func (k *routeKernel) namespaces() ([]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	var names []string

	for name, present := range k.present {
		if present {
			names = append(names, name)
		}
	}

	slices.Sort(names)

	return names, nil
}

func (k *routeKernel) runIP(ctx context.Context, args ...string) ([]byte, error) {
	k.calls++

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	ns := ""
	if len(args) >= 2 && args[0] == "-n" {
		ns, args = args[1], args[2:]
	}

	if ns != "" && !k.present[ns] {
		return nil, errors.New("Cannot open network namespace: No such file or directory")
	}

	command := strings.Join(args, " ")

	switch {
	case len(args) == 3 && args[0] == "netns" && args[1] == "pids":
		return k.processes(args[2])
	case args[0] == "netns":
		return nil, k.netns(args)
	case command == "-details -json link show":
		return k.inventory(ns)
	case strings.HasPrefix(command, "-4 -json route get ") && len(args) > 5:
		return k.routeGet(ns, args[4])
	case strings.HasPrefix(command, "-json link show dev "):
		return k.device(ns, args[4])
	case command == "-json -6 netconf show":
		return []byte(`[{"family":"inet6","interface":"lo"},{"family":"inet6","interface":"all"},{"family":"inet6","interface":"default"}]`), nil
	}

	if fixture, exists := managedNetworkReadbacks[command]; exists {
		w := k.wg[ns]
		if w == nil || k.find(ns, labWGInterface) == nil {
			return nil, errors.New("tunnel not configured")
		}

		return []byte(strings.Replace(fixture, `"mtu":1280`, `"mtu":`+w.mtu, 1)), nil
	}

	return nil, k.link(ns, args)
}

var errInjectedPids = errors.New("injected process inventory failure")

func (k *routeKernel) processes(name string) ([]byte, error) {
	if k.pidsFail == name {
		return nil, errInjectedPids
	}

	if !k.present[name] {
		return nil, errors.New("no such namespace")
	}

	return []byte(k.pids[name]), nil
}

func (k *routeKernel) netns(args []string) error {
	name := args[len(args)-1]

	skip, err := k.inject("netns " + args[1] + " " + name)
	if skip {
		return err
	}

	switch args[1] {
	case "add":
		k.present[name] = true
	case "delete":
		delete(k.present, name)
	}

	return err
}

func (k *routeKernel) inventory(ns string) ([]byte, error) {
	k.trace = append(k.trace, "read links "+ns)

	if k.onInventory != nil {
		k.onInventory(ns)
	}

	if k.armedReads > 0 {
		k.armedReads--
		return nil, errors.New("inventory failed")
	}

	links := []managedLink{{Name: "lo", Index: 1, Type: "loopback"}}
	if ns == "" {
		links = append(links, managedLink{Name: "eth0", Index: 2, Type: "ether"})
	}

	for _, l := range k.links {
		if l.ns == ns {
			link := managedLink{Name: l.name, Index: l.index, Type: "none", Alias: l.alias}
			link.LinkInfo.Kind = "wireguard"
			links = append(links, link)
		}
	}

	return json.Marshal(links)
}

func (k *routeKernel) routeGet(ns, destination string) ([]byte, error) {
	switch {
	case ns == "":
		return []byte(`[{"dst":"` + destination + `","gateway":"192.0.2.1","dev":"eth0","prefsrc":"192.0.2.2",` +
			`"flags":[],"uid":0,"cache":[]}]`), nil
	case k.hopRoute != "":
		return []byte(k.hopRoute), nil
	case k.find(ns, labWGInterface) != nil:
		return []byte(`[{"dst":"` + destination + `","dev":"wg0","prefsrc":"10.2.0.2","flags":[],"uid":0,"cache":[]}]`), nil
	}

	return nil, errors.New("network is unreachable")
}

func (k *routeKernel) device(ns, dev string) ([]byte, error) {
	mtu := "1500"

	switch w := k.wg[ns]; {
	case ns != "" && dev == "lo":
		mtu = "65536"
	case ns != "" && (w == nil || dev != labWGInterface || k.find(ns, dev) == nil):
		return nil, errors.New("device not found")
	case ns != "":
		mtu = w.mtu
	}

	return []byte(`[{"ifindex":2,"ifname":"` + dev + `","mtu":` + mtu + `}]`), nil
}

// link applies "ip link", "ip addr" and "ip route add" changes.
func (k *routeKernel) link(ns string, args []string) error {
	skip, err := k.inject(strings.TrimSpace(ns + " " + strings.Join(args, " ")))
	if skip {
		return err
	}

	command := strings.Join(args, " ")

	switch {
	case len(args) >= 5 && args[0] == "link" && args[1] == "add":
		target := ns
		if args[3] == "netns" {
			target = args[4]
		}

		k.next++
		k.links = append(k.links, &routeLink{ns: target, name: args[2], index: k.next})

	case len(args) == 6 && args[1] == "set" && args[4] == "alias":
		k.find(ns, args[3]).alias = args[5]

	case len(args) == 5 && args[1] == "set" && args[3] == "netns":
		k.find(ns, args[2]).ns = args[4]

	case len(args) == 5 && args[1] == "set" && args[3] == "name":
		k.find(ns, args[2]).name = args[4]
		k.wg[ns] = &routeWG{mtu: "1420"}

	case len(args) == 5 && args[1] == "set" && args[3] == "mtu":
		k.wg[ns].mtu = args[4]

	case len(args) == 4 && args[1] == "del":
		link := k.find(ns, args[3])
		if link == nil {
			return errors.Join(err, errors.New("no such device"))
		}

		k.links = slices.DeleteFunc(k.links, func(l *routeLink) bool { return l == link })

		if args[3] == labWGInterface {
			delete(k.wg, ns)
		}

	case strings.HasSuffix(command, labWGInterface+" up") || args[0] == "addr" || strings.Contains(command, "route add default"):

	default:
		k.t.Errorf("unexpected ip command in %q: %s", ns, command)
		return errors.New("unexpected ip command")
	}

	return err
}
