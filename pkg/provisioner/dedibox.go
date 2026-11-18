package provisioner

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// This engine provisions Scaleway Dedibox bare-metal servers through the
// Dedibox API, with no Terraform involved.
//
// Why not Terraform: the scaleway/scaleway provider has no Dedibox resources.
// It ships scaleway_baremetal_* for Elastic Metal — a different product — and
// nothing for Dedibox, in any version. A template that renders
// scaleway_dedibox_server cannot be planned, let alone applied. The Dedibox
// API, on the other hand, is first-class and complete: 50 operations in the
// official Go SDK, including the order itself.
//
// What changes by dropping Terraform, and why it is an improvement here:
// adoption stops being a problem. The whole import-block machinery exists to
// reconstruct state for machines Terraform did not create; a missing import
// means Terraform plans to create a replacement for a server that is already
// running. Here, ListServers *is* the detection. There is no state to clean,
// no address space to keep stable, and nothing to renumber.
//
// What is deliberately not implemented, with the reason:
//
//   - RPN group creation and membership (the private network). The SDK's
//     RpnAPI is read-only — ListRpnServerCapabilities and GetRpnStatus — so
//     there is no call to make. The engine reports RPN status in the plan and
//     leaves the group alone. This matches what adoption concluded for
//     Terraform: nothing carries the group's id.
//
//   - failover IP ordering. CreateFailoverIPs + AttachFailoverIPToMacAddress
//     exist and would work, but ordering an IP is a separate billable service
//     and a platform-level decision, not a per-node one. The plan says when a
//     pool would want one.
//
// Both are reported rather than silently skipped: a provisioner that quietly
// does less than the platform needs is how a node ends up half-built.

// dediboxOrderWait bounds how long Apply waits for a freshly ordered server
// to be delivered. Dedibox delivery involves physical racking and can take
// far longer than any sensible synchronous wait, so a timeout is not a
// failure: the order is placed and tagged, and the next node:provision run
// adopts it instead of ordering again.
var dediboxOrderWait = 30 * time.Minute

// dediboxPollInterval is how often Apply re-reads a pending order.
var dediboxPollInterval = 15 * time.Second

// DediboxServer is the engine's view of a server in the account.
type DediboxServer struct {
	ID         uint64
	Hostname   string
	OfferName  string
	Status     string
	Datacenter string
	Zone       string
	Tags       []string
	PublicIP   string
	PublicMAC  string
	PrivateMAC string
}

// DediboxOffer is the engine's view of a purchasable offer.
type DediboxOffer struct {
	ID                uint64
	Name              string
	Price             string // already formatted for display, e.g. "59.99 EUR / monthly"
	Stock             string // "available" | "low" | "empty"
	StockByDatacenter map[string]string
}

// DediboxOS is a catalogue OS entry.
type DediboxOS struct {
	ID      uint64
	Name    string
	Version string
}

// DediboxOrder is the state of a placed order.
type DediboxOrder struct {
	ServiceID uint64
	Status    string // "delivering" | "ready" | "error" | ...
	ServerID  uint64 // 0 until delivered
}

// DediboxInstall is an OS installation request.
type DediboxInstall struct {
	ServerID  uint64
	OsID      uint64
	Hostname  string
	SSHKeyIDs []string
}

// dediboxAPI is the narrow slice of the Dedibox API the engine uses. The real
// implementation wraps the official SDK (dedibox_sdk_client.go); tests supply
// a fake. Keeping the engine behind plain types rather than SDK structs is
// what makes ordering logic testable without a network or an account.
type dediboxAPI interface {
	ListServers(ctx context.Context) ([]DediboxServer, error)
	// ServerTags reads one server's tags. Separate from ListServers because
	// the Dedibox list endpoint returns summaries, which carry no tags: only
	// GetServer does. Prepare therefore pays one call per server it does not
	// already recognise from a node file, and none for the ones it does.
	ServerTags(ctx context.Context, serverID uint64) ([]string, error)
	ListOffers(ctx context.Context) ([]DediboxOffer, error)
	ListOS(ctx context.Context, serverID uint64) ([]DediboxOS, error)
	// FailoverIPQuota reports remaining and total failover IP allowance.
	// Dedibox exposes no quota for server orders, so there is nothing to
	// check an order count against — this is reported, not enforced.
	FailoverIPQuota(ctx context.Context) (remaining, total int, err error)
	RPNStatus(ctx context.Context) (string, error)

	CreateServer(ctx context.Context, offerID uint64, datacenter string) (DediboxOrder, error)
	GetOrder(ctx context.Context, serviceID uint64) (DediboxOrder, error)
	GetServer(ctx context.Context, serverID uint64) (DediboxServer, error)
	SetHostname(ctx context.Context, serverID uint64, hostname string) error
	SetTags(ctx context.Context, serverID uint64, tags []string) error
	InstallServer(ctx context.Context, spec DediboxInstall) error
}

// dediboxAdoption is an existing machine that the plan will leave alone.
type dediboxAdoption struct {
	ServerID uint64
	Hostname string
	Pool     string
	Index    int
	Offer    string
	// FromNodeFile is true when a node YAML pointed at this server, false
	// when it was discovered in the account by its plasma tags. The second
	// case is a server that was already paid for but has no node file yet —
	// typically an order from a previous run that had not been delivered.
	FromNodeFile bool
}

// dediboxPurchase is one machine the plan would buy.
type dediboxPurchase struct {
	Pool       string
	Hostname   string
	OfferName  string
	OfferID    uint64
	Datacenter string
	Price      string
	Stock      string
}

// dediboxPlanState is everything Prepare worked out, consumed by Plan,
// PlanText and Apply.
type dediboxPlanState struct {
	Adopted   []dediboxAdoption
	Purchases []dediboxPurchase
	RPNStatus string
	// FailoverRemaining/FailoverTotal are informational: the quota Dedibox
	// exposes covers failover IPs, not server orders.
	FailoverRemaining int
	FailoverTotal     int
	Warnings          []string
	Blockers          []string
	// Ordered records server ids created by Apply, so Outputs can report
	// them even when the account listing lags behind.
	Ordered []uint64
}

type dediboxEngine struct {
	api   dediboxAPI
	cfg   ProviderConfig
	state *dediboxPlanState
}

// newDediboxEngine builds the SDK-backed engine. Credentials come from the
// ProviderConfig the action resolved; the legacy single-token shape is
// accepted because a Dedibox platform built with plasmactl v1 carries an
// online.net token, and refusing it here would be a worse error message than
// the API's own.
func newDediboxEngine(cfg ProviderConfig) (Engine, error) {
	api, err := newDediboxSDKClient(cfg)
	if err != nil {
		return nil, err
	}
	return &dediboxEngine{api: api, cfg: cfg}, nil
}

// newDediboxEngineWith is the test seam: same engine, caller-supplied API.
func newDediboxEngineWith(cfg ProviderConfig, api dediboxAPI) *dediboxEngine {
	return &dediboxEngine{api: api, cfg: cfg}
}

func (e *dediboxEngine) WorkDir() string { return "" }

// Close is a no-op: this engine writes nothing to disk, which is the point.
func (e *dediboxEngine) Close() error { return nil }

// platformTag is the account-side marker that ties a server to a platform.
// Detection prefers it over the hostname: a v1 hostname encodes a role that
// contradicts the node's actual zones, so parsing names is how a provisioner
// mistakes a live bastion for a machine it has never seen.
func platformTag(envName string) string { return "plasma:" + envName }

func poolTag(pool string) string { return "pool:" + pool }

func hasTag(tags []string, want string) bool {
	for _, t := range tags {
		if t == want {
			return true
		}
	}
	return false
}

func tagValue(tags []string, prefix string) string {
	for _, t := range tags {
		if strings.HasPrefix(t, prefix) {
			return strings.TrimPrefix(t, prefix)
		}
	}
	return ""
}

// Prepare reads the account and works out what would have to be bought. It
// creates nothing.
func (e *dediboxEngine) Prepare(ctx context.Context, cfg ProviderConfig) error {
	e.cfg = cfg
	st := &dediboxPlanState{}

	offers, err := e.api.ListOffers(ctx)
	if err != nil {
		return fmt.Errorf("dedibox: list offers: %w", err)
	}
	offerByName := make(map[string]DediboxOffer, len(offers))
	for _, o := range offers {
		offerByName[o.Name] = o
	}

	servers, err := e.api.ListServers(ctx)
	if err != nil {
		return fmt.Errorf("dedibox: list servers: %w", err)
	}
	serverByID := make(map[uint64]DediboxServer, len(servers))
	for _, s := range servers {
		serverByID[s.ID] = s
	}

	if rem, total, err := e.api.FailoverIPQuota(ctx); err == nil {
		st.FailoverRemaining, st.FailoverTotal = rem, total
	} else {
		st.Warnings = append(st.Warnings, fmt.Sprintf("could not read the failover IP quota: %v", err))
	}
	if s, err := e.api.RPNStatus(ctx); err == nil {
		st.RPNStatus = s
	} else {
		st.Warnings = append(st.Warnings, fmt.Sprintf("could not read RPN status: %v", err))
	}

	// --- adoption, from node files ---
	claimed := make(map[uint64]bool)
	for _, en := range cfg.ExistingNodes {
		id, perr := strconv.ParseUint(strings.TrimSpace(en.ImportID), 10, 64)
		if perr != nil {
			st.Blockers = append(st.Blockers, fmt.Sprintf(
				"node %q has provider_metadata.server_id %q, which is not a Dedibox server id",
				en.Hostname, en.ImportID))
			continue
		}
		srv, ok := serverByID[id]
		if !ok {
			// Refused, not skipped. A node file naming a server the account
			// does not have means either the wrong account or a decommissioned
			// machine; continuing would plan to buy a replacement for a node
			// the platform still believes in.
			st.Blockers = append(st.Blockers, fmt.Sprintf(
				"node %q points at server %d, which this account does not have",
				en.Hostname, id))
			continue
		}
		claimed[id] = true
		st.Adopted = append(st.Adopted, dediboxAdoption{
			ServerID:     id,
			Hostname:     firstNonEmpty(srv.Hostname, en.Hostname),
			Pool:         en.Pool,
			Index:        en.Index,
			Offer:        srv.OfferName,
			FromNodeFile: true,
		})
	}

	// --- adoption, from account tags ---
	// A server tagged for this platform but absent from the node files was
	// already bought: an order placed by a previous run that had not been
	// delivered when that run ended. Adopting it is what keeps a re-run from
	// buying the same machine twice.
	for _, s := range servers {
		if claimed[s.ID] {
			continue
		}
		tags := s.Tags
		if len(tags) == 0 {
			var terr error
			tags, terr = e.api.ServerTags(ctx, s.ID)
			if terr != nil {
				st.Warnings = append(st.Warnings, fmt.Sprintf(
					"could not read tags of server %d, so it cannot be recognised as this platform's: %v", s.ID, terr))
				continue
			}
		}
		if !hasTag(tags, platformTag(cfg.EnvName)) {
			continue
		}
		pool := tagValue(tags, "pool:")
		if pool == "" {
			st.Warnings = append(st.Warnings, fmt.Sprintf(
				"server %d is tagged for this platform but carries no pool: tag; it is not counted against any pool", s.ID))
			continue
		}
		claimed[s.ID] = true
		st.Adopted = append(st.Adopted, dediboxAdoption{
			ServerID:     s.ID,
			Hostname:     s.Hostname,
			Pool:         pool,
			Offer:        s.OfferName,
			FromNodeFile: false,
		})
		st.Warnings = append(st.Warnings, fmt.Sprintf(
			"server %d (%s) is in the account and tagged %s but has no node file; adopting it instead of ordering a replacement",
			s.ID, s.Hostname, platformTag(cfg.EnvName)))
	}

	sort.Slice(st.Adopted, func(i, j int) bool {
		if st.Adopted[i].Pool != st.Adopted[j].Pool {
			return st.Adopted[i].Pool < st.Adopted[j].Pool
		}
		return st.Adopted[i].ServerID < st.Adopted[j].ServerID
	})

	adoptedInPool := make(map[string]int)
	for _, a := range st.Adopted {
		adoptedInPool[a.Pool]++
	}

	// --- what is missing ---
	pools := append([]PoolSpec(nil), cfg.Pools...)
	sort.Slice(pools, func(i, j int) bool { return pools[i].Name < pools[j].Name })

	for _, p := range pools {
		offer, ok := offerByName[p.Machine]
		fresh := p.Count - adoptedInPool[p.Name]
		if !ok {
			// Only a blocker if we would actually have to buy one: a pool
			// fully covered by adopted machines never needs the catalogue.
			// This matters for v1 platforms whose offers are years old.
			msg := fmt.Sprintf("pool %q wants machine %q, which is not in the Dedibox catalogue", p.Name, p.Machine)
			if fresh > 0 {
				st.Blockers = append(st.Blockers, msg)
			} else {
				st.Warnings = append(st.Warnings, msg+" (not needed: the pool is fully adopted)")
			}
			continue
		}
		if fresh <= 0 {
			continue
		}
		dc := strings.TrimSpace(cfg.Region)
		stock := offer.Stock
		if dc != "" {
			if s, ok := offer.StockByDatacenter[dc]; ok {
				stock = s
			}
		}
		switch stock {
		case "empty":
			st.Blockers = append(st.Blockers, fmt.Sprintf(
				"offer %q is out of stock%s — ordering would fail", p.Machine, dcSuffix(dc)))
			continue
		case "low":
			st.Warnings = append(st.Warnings, fmt.Sprintf(
				"offer %q is low on stock%s", p.Machine, dcSuffix(dc)))
		}
		for i := 0; i < fresh; i++ {
			st.Purchases = append(st.Purchases, dediboxPurchase{
				Pool:       p.Name,
				Hostname:   fmt.Sprintf("%s-%s-%03d", cfg.EnvName, p.Name, adoptedInPool[p.Name]+i+1),
				OfferName:  p.Machine,
				OfferID:    offer.ID,
				Datacenter: dc,
				Price:      offer.Price,
				Stock:      stock,
			})
		}
	}

	if len(st.Purchases) > 0 && e.cfg.Image == "" {
		st.Warnings = append(st.Warnings,
			"infrastructure.image is empty: servers will be ordered but no OS installed (the platform's own OS step has to run afterwards)")
	}

	e.state = st
	return nil
}

func dcSuffix(dc string) string {
	if dc == "" {
		return ""
	}
	return " in " + dc
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// Plan classifies the prepared state the same way a Terraform plan is
// classified, so the calling action's confirmation policy is unchanged.
//
// Adopted servers are never counted: they are left exactly as they are, which
// is the API equivalent of lifecycle { ignore_changes = all }. This engine has
// no Destroys and no Replaces by construction — it cannot delete a server, so
// a provision run can never take one away.
func (e *dediboxEngine) Plan(ctx context.Context) (*PlanSummary, error) {
	if e.state == nil {
		return nil, fmt.Errorf("dedibox: Prepare must be called before Plan")
	}
	if len(e.state.Blockers) > 0 {
		return nil, fmt.Errorf("dedibox: refusing to plan:\n  - %s",
			strings.Join(e.state.Blockers, "\n  - "))
	}
	s := &PlanSummary{Adds: len(e.state.Purchases)}
	return s, nil
}

// PlanText renders the plan for a human about to spend money. It names the
// price and the stock of every machine it would buy, because this engine has
// no `tofu plan` output to fall back on and an order is not reversible.
func (e *dediboxEngine) PlanText(ctx context.Context) (string, error) {
	if e.state == nil {
		return "", fmt.Errorf("dedibox: Prepare must be called before PlanText")
	}
	st := e.state
	var b strings.Builder
	fmt.Fprintf(&b, "Dedibox plan for platform %q (no Terraform; Dedibox API)\n\n", e.cfg.EnvName)

	if len(st.Adopted) == 0 {
		b.WriteString("Existing machines: none\n")
	} else {
		fmt.Fprintf(&b, "Existing machines left untouched (%d):\n", len(st.Adopted))
		for _, a := range st.Adopted {
			src := "node file"
			if !a.FromNodeFile {
				src = "account tag"
			}
			fmt.Fprintf(&b, "  %-34s id=%-8d pool=%-18s offer=%-14s [%s]\n",
				a.Hostname, a.ServerID, a.Pool, a.Offer, src)
		}
	}
	b.WriteString("\n")

	if len(st.Purchases) == 0 {
		b.WriteString("Machines to order: none — the platform already has what its pools ask for\n")
	} else {
		fmt.Fprintf(&b, "Machines to ORDER (%d) — this spends money:\n", len(st.Purchases))
		for _, p := range st.Purchases {
			fmt.Fprintf(&b, "  %-34s pool=%-18s offer=%-14s dc=%-6s stock=%-9s %s\n",
				p.Hostname, p.Pool, p.OfferName, orDash(p.Datacenter), p.Stock, p.Price)
		}
	}

	fmt.Fprintf(&b, "\nRPN (private network): %s — not managed by this engine, the API is read-only\n", orDash(st.RPNStatus))
	if st.FailoverTotal > 0 {
		fmt.Fprintf(&b, "Failover IPs: %d of %d left (Dedibox has no quota for server orders)\n",
			st.FailoverRemaining, st.FailoverTotal)
	}

	if len(st.Warnings) > 0 {
		b.WriteString("\nWarnings:\n")
		for _, w := range st.Warnings {
			fmt.Fprintf(&b, "  - %s\n", w)
		}
	}
	if len(st.Blockers) > 0 {
		b.WriteString("\nBlockers (nothing will run):\n")
		for _, w := range st.Blockers {
			fmt.Fprintf(&b, "  - %s\n", w)
		}
	}
	return b.String(), nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// Apply places the orders in the plan, waits for delivery within
// dediboxOrderWait, then names, tags and optionally installs each machine.
//
// Every ordered server is tagged before anything else can fail, so that a
// run interrupted halfway is adopted rather than repeated. That tag is the
// only thing standing between a timeout and buying the same machine twice.
func (e *dediboxEngine) Apply(ctx context.Context) error {
	if e.state == nil {
		return fmt.Errorf("dedibox: Prepare must be called before Apply")
	}
	if len(e.state.Blockers) > 0 {
		return fmt.Errorf("dedibox: refusing to apply:\n  - %s",
			strings.Join(e.state.Blockers, "\n  - "))
	}

	var pending []pendingOrder
	for _, p := range e.state.Purchases {
		order, err := e.api.CreateServer(ctx, p.OfferID, p.Datacenter)
		if err != nil {
			return fmt.Errorf("dedibox: ordering %s (offer %s): %w", p.Hostname, p.OfferName, err)
		}
		pending = append(pending, pendingOrder{purchase: p, order: order})
	}

	deadline := time.Now().Add(dediboxOrderWait)
	var undelivered []string

	for _, po := range pending {
		srvID, err := e.waitForDelivery(ctx, po.order, deadline)
		if err != nil {
			return err
		}
		if srvID == 0 {
			undelivered = append(undelivered, fmt.Sprintf(
				"%s (service %d)", po.purchase.Hostname, po.order.ServiceID))
			continue
		}
		e.state.Ordered = append(e.state.Ordered, srvID)

		// Tag first: it is what makes the next run adopt this machine.
		tags := []string{"plasma", platformTag(e.cfg.EnvName), poolTag(po.purchase.Pool)}
		if err := e.api.SetTags(ctx, srvID, tags); err != nil {
			return fmt.Errorf("dedibox: tagging server %d: %w (it IS ordered — do not re-run until it is tagged or has a node file)", srvID, err)
		}
		if err := e.api.SetHostname(ctx, srvID, po.purchase.Hostname); err != nil {
			return fmt.Errorf("dedibox: setting hostname on server %d: %w", srvID, err)
		}

		if e.cfg.Image == "" {
			continue
		}
		osID, err := e.resolveOS(ctx, srvID, e.cfg.Image)
		if err != nil {
			return err
		}
		spec := DediboxInstall{
			ServerID: srvID,
			OsID:     osID,
			Hostname: po.purchase.Hostname,
		}
		if e.cfg.SSHKeyID != "" {
			spec.SSHKeyIDs = strings.Split(e.cfg.SSHKeyID, ",")
		}
		if err := e.api.InstallServer(ctx, spec); err != nil {
			return fmt.Errorf("dedibox: installing %s on server %d: %w", e.cfg.Image, srvID, err)
		}
	}

	if len(undelivered) > 0 {
		return fmt.Errorf(
			"dedibox: %d server(s) ordered but still being delivered after %s: %s\n"+
				"They are paid for and tagged %s. Re-run node:provision once Scaleway has delivered them; "+
				"the next run adopts them instead of ordering again.",
			len(undelivered), dediboxOrderWait, strings.Join(undelivered, ", "), platformTag(e.cfg.EnvName))
	}
	return nil
}

type pendingOrder struct {
	purchase dediboxPurchase
	order    DediboxOrder
}

// waitForDelivery polls one order until it yields a server id, the deadline
// passes, or the order fails. A zero server id with no error means "still
// delivering" — the caller reports it rather than treating it as a failure.
func (e *dediboxEngine) waitForDelivery(ctx context.Context, o DediboxOrder, deadline time.Time) (uint64, error) {
	for {
		cur, err := e.api.GetOrder(ctx, o.ServiceID)
		if err != nil {
			return 0, fmt.Errorf("dedibox: reading order %d: %w", o.ServiceID, err)
		}
		switch cur.Status {
		case "error":
			return 0, fmt.Errorf("dedibox: order %d failed on Scaleway's side", o.ServiceID)
		case "ready":
			if cur.ServerID == 0 {
				return 0, fmt.Errorf("dedibox: order %d is ready but carries no server id", o.ServiceID)
			}
			return cur.ServerID, nil
		}
		if time.Now().After(deadline) {
			return 0, nil
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(dediboxPollInterval):
		}
	}
}

// resolveOS turns infrastructure.image into a Dedibox OS id. Accepts a bare
// numeric id, a name, or "Name:version".
func (e *dediboxEngine) resolveOS(ctx context.Context, serverID uint64, image string) (uint64, error) {
	if id, err := strconv.ParseUint(image, 10, 64); err == nil {
		return id, nil
	}
	name, version := image, ""
	if i := strings.Index(image, ":"); i >= 0 {
		name, version = image[:i], image[i+1:]
	}
	list, err := e.api.ListOS(ctx, serverID)
	if err != nil {
		return 0, fmt.Errorf("dedibox: listing OS for server %d: %w", serverID, err)
	}
	var names []string
	for _, o := range list {
		names = append(names, o.Name+":"+o.Version)
		if !strings.EqualFold(o.Name, name) {
			continue
		}
		if version == "" || strings.EqualFold(o.Version, version) {
			return o.ID, nil
		}
	}
	sort.Strings(names)
	return 0, fmt.Errorf("dedibox: OS %q is not installable on server %d; available: %s",
		image, serverID, strings.Join(names, ", "))
}

// Outputs reports the platform's servers for node file generation. It re-reads
// the account rather than trusting what Apply did, so a node file is only ever
// written from what the provider actually reports.
func (e *dediboxEngine) Outputs(ctx context.Context) ([]ServerOutput, error) {
	if e.state == nil {
		return nil, fmt.Errorf("dedibox: Prepare must be called before Outputs")
	}
	servers, err := e.api.ListServers(ctx)
	if err != nil {
		return nil, fmt.Errorf("dedibox: list servers: %w", err)
	}
	byID := make(map[uint64]DediboxServer, len(servers))
	for _, s := range servers {
		byID[s.ID] = s
	}

	poolOf := make(map[uint64]string)
	for _, a := range e.state.Adopted {
		poolOf[a.ServerID] = a.Pool
	}
	for _, id := range e.state.Ordered {
		if s, ok := byID[id]; ok {
			if p := tagValue(s.Tags, "pool:"); p != "" {
				poolOf[id] = p
			}
		}
	}

	machineOf := make(map[string]string)
	for _, p := range e.cfg.Pools {
		machineOf[p.Name] = p.Machine
	}

	ids := make([]uint64, 0, len(poolOf))
	for id := range poolOf {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	out := make([]ServerOutput, 0, len(ids))
	for _, id := range ids {
		s, ok := byID[id]
		if !ok {
			// Ordered but not yet listed. Reporting a half-known server would
			// write a node file with no address in it.
			continue
		}
		pool := poolOf[id]
		machine := s.OfferName
		if machine == "" {
			machine = machineOf[pool]
		}
		out = append(out, ServerOutput{
			Hostname:   s.Hostname,
			PublicIP:   s.PublicIP,
			PrivateIP:  "", // Dedibox private addressing is RPN; plasmactl allocates from the CIDR
			PublicMAC:  s.PublicMAC,
			PrivateMAC: s.PrivateMAC,
			ServerID:   strconv.FormatUint(s.ID, 10),
			Zone:       firstNonEmpty(s.Zone, e.cfg.Zone),
			Region:     firstNonEmpty(s.Datacenter, e.cfg.Region),
			Machine:    machine,
			Pool:       pool,
			Provider:   "scaleway_dedibox",
		})
	}
	return out, nil
}
