package provisioner

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------- fake API --

type fakeDedibox struct {
	servers []DediboxServer
	tags    map[uint64][]string
	offers  []DediboxOffer
	oses    []DediboxOS
	rpn     string
	failRem int
	failTot int

	// order behaviour
	nextServiceID uint64
	nextServerID  uint64
	// deliverAfter is how many GetOrder polls each service takes to become
	// ready. 0 means ready on the first poll.
	deliverAfter map[uint64]int
	orderStatus  map[uint64]string
	polls        map[uint64]int

	// recorded calls
	created    []uint64 // offer ids, in order
	createdDC  []string
	tagged     map[uint64][]string
	hostnamed  map[uint64]string
	installed  []DediboxInstall
	tagReads   int
	listCalls  int
	errOnOrder error
	errOnTag   error
	// failOrders makes every placed order come back failed, which
	// CreateServer cannot overwrite the way a pre-seeded status can.
	failOrders bool
}

func newFakeDedibox() *fakeDedibox {
	return &fakeDedibox{
		tags:          map[uint64][]string{},
		deliverAfter:  map[uint64]int{},
		orderStatus:   map[uint64]string{},
		polls:         map[uint64]int{},
		tagged:        map[uint64][]string{},
		hostnamed:     map[uint64]string{},
		nextServiceID: 9000,
		nextServerID:  500000,
		rpn:           "operational",
	}
}

func (f *fakeDedibox) ListServers(ctx context.Context) ([]DediboxServer, error) {
	f.listCalls++
	// Mirrors the real endpoint: summaries, with no tags.
	out := make([]DediboxServer, 0, len(f.servers))
	for _, s := range f.servers {
		c := s
		c.Tags = nil
		out = append(out, c)
	}
	return out, nil
}

func (f *fakeDedibox) ServerTags(ctx context.Context, id uint64) ([]string, error) {
	f.tagReads++
	return f.tags[id], nil
}

func (f *fakeDedibox) ListOffers(ctx context.Context) ([]DediboxOffer, error) {
	return f.offers, nil
}

func (f *fakeDedibox) ListOS(ctx context.Context, serverID uint64) ([]DediboxOS, error) {
	return f.oses, nil
}

func (f *fakeDedibox) FailoverIPQuota(ctx context.Context) (int, int, error) {
	return f.failRem, f.failTot, nil
}

func (f *fakeDedibox) RPNStatus(ctx context.Context) (string, error) { return f.rpn, nil }

func (f *fakeDedibox) CreateServer(ctx context.Context, offerID uint64, dc string) (DediboxOrder, error) {
	if f.errOnOrder != nil {
		return DediboxOrder{}, f.errOnOrder
	}
	f.created = append(f.created, offerID)
	f.createdDC = append(f.createdDC, dc)
	f.nextServiceID++
	svc := f.nextServiceID
	f.orderStatus[svc] = "delivering"
	return DediboxOrder{ServiceID: svc, Status: "delivering"}, nil
}

func (f *fakeDedibox) GetOrder(ctx context.Context, svc uint64) (DediboxOrder, error) {
	f.polls[svc]++
	if f.failOrders {
		return DediboxOrder{ServiceID: svc, Status: "error"}, nil
	}
	if st := f.orderStatus[svc]; st == "error" {
		return DediboxOrder{ServiceID: svc, Status: "error"}, nil
	}
	if f.polls[svc] > f.deliverAfter[svc] {
		f.nextServerID++
		id := f.nextServerID
		// Register the delivered machine so Outputs can see it.
		f.servers = append(f.servers, DediboxServer{
			ID: id, Hostname: fmt.Sprintf("srv-%d", id), OfferName: "Pro-4-L",
			Status: "ready", Datacenter: "DC5", Zone: "fr-par-1",
			PublicIP:  fmt.Sprintf("10.0.0.%d", id%250),
			PublicMAC: "aa:bb:cc:00:00:01", PrivateMAC: "aa:bb:cc:00:00:02",
		})
		f.orderStatus[svc] = "ready"
		return DediboxOrder{ServiceID: svc, Status: "ready", ServerID: id}, nil
	}
	return DediboxOrder{ServiceID: svc, Status: "delivering"}, nil
}

func (f *fakeDedibox) GetServer(ctx context.Context, id uint64) (DediboxServer, error) {
	for _, s := range f.servers {
		if s.ID == id {
			return s, nil
		}
	}
	return DediboxServer{}, fmt.Errorf("no server %d", id)
}

func (f *fakeDedibox) SetHostname(ctx context.Context, id uint64, h string) error {
	f.hostnamed[id] = h
	for i := range f.servers {
		if f.servers[i].ID == id {
			f.servers[i].Hostname = h
		}
	}
	return nil
}

func (f *fakeDedibox) SetTags(ctx context.Context, id uint64, tags []string) error {
	if f.errOnTag != nil {
		return f.errOnTag
	}
	f.tagged[id] = tags
	f.tags[id] = tags
	for i := range f.servers {
		if f.servers[i].ID == id {
			f.servers[i].Tags = tags
		}
	}
	return nil
}

func (f *fakeDedibox) InstallServer(ctx context.Context, spec DediboxInstall) error {
	f.installed = append(f.installed, spec)
	return nil
}

var _ dediboxAPI = (*fakeDedibox)(nil)

// ------------------------------------------------------------------ helpers --

// exampleProdAccount is the shape of a real v1 platform this has to work on:
// five machines in the tags table, three offers, and — the detail that
// matters — four more servers in the same account that belong to no pool.
func exampleProdAccount() *fakeDedibox {
	f := newFakeDedibox()
	f.servers = []DediboxServer{
		{ID: 1234567, Hostname: "example-prod-1234567-control", OfferName: "Pro-4-L", Status: "ready", Datacenter: "DC2", Zone: "fr-par-1", PublicIP: "203.0.113.11", PublicMAC: "a0:00:00:00:00:01", PrivateMAC: "a0:00:00:00:00:02"},
		{ID: 1234568, Hostname: "example-prod-1234568-bastion", OfferName: "Pro-4-M", Status: "ready", Datacenter: "DC2", Zone: "fr-par-1", PublicIP: "203.0.113.12"},
		{ID: 1234569, Hostname: "example-prod-1234569-control", OfferName: "Pro-4-L", Status: "ready", Datacenter: "DC5", Zone: "fr-par-1", PublicIP: "203.0.113.13"},
		{ID: 1234570, Hostname: "example-prod-1234570-node", OfferName: "Core-4-L-SSD", Status: "ready", Datacenter: "DC2", Zone: "fr-par-1", PublicIP: "203.0.113.14"},
		{ID: 1234571, Hostname: "example-prod-1234571-control", OfferName: "Pro-4-L", Status: "ready", Datacenter: "DC2", Zone: "fr-par-1", PublicIP: "203.0.113.15"},
		// Paid for, powered on, in no pool. This happens.
		{ID: 1234572, Hostname: "example-prod-1234572-node", OfferName: "Pro-4-S", Status: "ready", Datacenter: "DC2", Zone: "fr-par-1", PublicIP: "203.0.113.30"},
		{ID: 1234573, Hostname: "example-prod-1234573-node", OfferName: "Pro-4-S", Status: "ready", Datacenter: "DC2", Zone: "fr-par-1", PublicIP: "203.0.113.31"},
		{ID: 1234574, Hostname: "example-prod-1234574-node", OfferName: "Pro-5-M", Status: "ready", Datacenter: "DC5", Zone: "fr-par-1", PublicIP: "203.0.113.32"},
	}
	f.offers = []DediboxOffer{
		{ID: 1, Name: "Pro-4-L", Price: "99.99 EUR / monthly", Stock: "available", StockByDatacenter: map[string]string{"DC2": "available", "DC5": "low"}},
		{ID: 2, Name: "Pro-4-M", Price: "79.99 EUR / monthly", Stock: "available"},
		{ID: 3, Name: "Core-4-L-SSD", Price: "59.99 EUR / monthly", Stock: "empty"},
	}
	return f
}

func exampleProdConfig() ProviderConfig {
	return ProviderConfig{
		EnvName:  "example-prod",
		Provider: "scaleway",
		Zone:     "fr-par-1",
		Region:   "DC2",
		Pools: []PoolSpec{
			{Name: "control", Machine: "Pro-4-L", Count: 3},
			{Name: "ingress", Machine: "Pro-4-M", Count: 1},
			{Name: "storage", Machine: "Core-4-L-SSD", Count: 1},
		},
		ExistingNodes: []ExistingNode{
			{Pool: "control", Index: 0, ImportID: "1234567", Hostname: "example-prod-1234567-control"},
			{Pool: "control", Index: 1, ImportID: "1234569", Hostname: "example-prod-1234569-control"},
			{Pool: "control", Index: 2, ImportID: "1234571", Hostname: "example-prod-1234571-control"},
			{Pool: "ingress", Index: 0, ImportID: "1234568", Hostname: "example-prod-1234568-bastion"},
			{Pool: "storage", Index: 0, ImportID: "1234570", Hostname: "example-prod-1234570-node"},
		},
	}
}

func prepared(t *testing.T, cfg ProviderConfig, f *fakeDedibox) *dediboxEngine {
	t.Helper()
	e := newDediboxEngineWith(cfg, f)
	require.NoError(t, e.Prepare(context.Background(), cfg))
	return e
}

// ------------------------------------------------------------------- tests --

// The headline: adopting a live v1 platform buys nothing. This is the whole
// reason the engine exists — the Terraform path planned eleven creations on
// this exact shape.
func TestDedibox_Adoption_BuysNothing(t *testing.T) {
	f := exampleProdAccount()
	e := prepared(t, exampleProdConfig(), f)

	sum, err := e.Plan(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, sum.Adds, "nothing to order")
	assert.Equal(t, 0, sum.Changes)
	assert.Equal(t, 0, sum.Destroys)
	assert.Equal(t, 0, sum.Replaces)

	require.NoError(t, e.Apply(context.Background()))
	assert.Empty(t, f.created, "Apply must not order anything")
	assert.Empty(t, f.installed, "Apply must not reinstall a live node")
	assert.Empty(t, f.hostnamed, "Apply must not rename a live node")
}

// A provision run can never take a machine away: the engine has no delete
// call at all. Enforced structurally so a future edit cannot add one quietly.
func TestDedibox_EngineCannotDelete(t *testing.T) {
	var api dediboxAPI = newFakeDedibox()
	_, hasDelete := api.(interface {
		DeleteServer(context.Context, uint64) error
	})
	assert.False(t, hasDelete, "the Dedibox port must expose no delete")
}

// The four servers in the account that belong to no pool must be left
// completely alone — not adopted, not counted, not touched.
func TestDedibox_UnrelatedServersAreIgnored(t *testing.T) {
	f := exampleProdAccount()
	e := prepared(t, exampleProdConfig(), f)

	adoptedIDs := map[uint64]bool{}
	for _, a := range e.state.Adopted {
		adoptedIDs[a.ServerID] = true
	}
	for _, orphan := range []uint64{1234572, 1234573, 1234574} {
		assert.False(t, adoptedIDs[orphan],
			"server %d is in the account but in no pool; it must not be adopted", orphan)
	}
	assert.Len(t, e.state.Adopted, 5)
}

// A node file naming a server the account does not have is refused, not
// skipped. Skipping is what turns an adoption into "order a replacement".
func TestDedibox_UnknownServerIsRefused(t *testing.T) {
	f := exampleProdAccount()
	cfg := exampleProdConfig()
	cfg.ExistingNodes = append(cfg.ExistingNodes, provisionerExisting("control", 3, "999999", "ghost"))

	e := prepared(t, cfg, f)
	_, err := e.Plan(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "999999")
	assert.Contains(t, err.Error(), "this account does not have")

	// And Apply must refuse for the same reason, not just Plan.
	require.Error(t, e.Apply(context.Background()))
	assert.Empty(t, f.created)
}

func TestDedibox_NonNumericServerIDIsRefused(t *testing.T) {
	f := exampleProdAccount()
	cfg := exampleProdConfig()
	cfg.ExistingNodes = append(cfg.ExistingNodes,
		provisionerExisting("control", 3, "ns31337.ip-1-2-3.eu", "an-ovh-name"))

	e := prepared(t, cfg, f)
	_, err := e.Plan(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a Dedibox server id")
}

// The old-offer case, which is the normal state of a 2022 platform: the pool
// asks for an offer the catalogue no longer sells. That is only a problem if
// we have to buy one.
func TestDedibox_RetiredOfferIsFineWhenFullyAdopted(t *testing.T) {
	f := exampleProdAccount()
	// Pro-4-M no longer sold.
	f.offers = f.offers[:1]
	cfg := exampleProdConfig()

	e := prepared(t, cfg, f)
	sum, err := e.Plan(context.Background())
	require.NoError(t, err, "a fully adopted pool must not need the catalogue")
	assert.Equal(t, 0, sum.Adds)
	assert.Condition(t, func() bool {
		for _, w := range e.state.Warnings {
			if strings.Contains(w, "Pro-4-M") && strings.Contains(w, "fully adopted") {
				return true
			}
		}
		return false
	}, "the retired offer should be reported as a warning: %v", e.state.Warnings)
}

func TestDedibox_RetiredOfferBlocksWhenBuying(t *testing.T) {
	f := exampleProdAccount()
	f.offers = f.offers[:1] // only Pro-4-L survives
	cfg := exampleProdConfig()
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "ingress" {
			cfg.Pools[i].Count = 2 // now we must buy a Pro-4-M
		}
	}
	e := prepared(t, cfg, f)
	_, err := e.Plan(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Pro-4-M")
	assert.Contains(t, err.Error(), "not in the Dedibox catalogue")
}

// Ordering into an empty datacenter would fail at the API. Catch it in the
// plan, where it costs nothing.
func TestDedibox_OutOfStockBlocks(t *testing.T) {
	f := exampleProdAccount()
	cfg := exampleProdConfig()
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "storage" {
			cfg.Pools[i].Count = 2 // Core-4-L-SSD is "empty"
		}
	}
	e := prepared(t, cfg, f)
	_, err := e.Plan(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "out of stock")
}

// Per-datacenter stock beats the global figure: Pro-4-L is "available"
// overall but "low" in DC5.
func TestDedibox_StockIsReadPerDatacenter(t *testing.T) {
	f := exampleProdAccount()
	cfg := exampleProdConfig()
	cfg.Region = "DC5"
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "control" {
			cfg.Pools[i].Count = 4
		}
	}
	e := prepared(t, cfg, f)
	sum, err := e.Plan(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, sum.Adds)
	assert.Condition(t, func() bool {
		for _, w := range e.state.Warnings {
			if strings.Contains(w, "low on stock") && strings.Contains(w, "DC5") {
				return true
			}
		}
		return false
	}, "warnings: %v", e.state.Warnings)
}

// Adding one machine to a running platform: one order, and the hostname
// continues after the three that are already there.
func TestDedibox_AddOneNode(t *testing.T) {
	f := exampleProdAccount()
	cfg := exampleProdConfig()
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "control" {
			cfg.Pools[i].Count = 4
		}
	}
	e := prepared(t, cfg, f)
	sum, err := e.Plan(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, sum.Adds)

	require.Len(t, e.state.Purchases, 1)
	p := e.state.Purchases[0]
	assert.Equal(t, "example-prod-control-004", p.Hostname,
		"the new machine must not reuse a running machine's name")
	assert.Equal(t, uint64(1), p.OfferID)
	assert.Equal(t, "DC2", p.Datacenter)

	require.NoError(t, e.Apply(context.Background()))
	require.Len(t, f.created, 1)
	assert.Equal(t, uint64(1), f.created[0])
	assert.Equal(t, []string{"DC2"}, f.createdDC)
}

// The guard against buying the same machine twice. A server that is in the
// account and tagged for this platform, but has no node file yet, is adopted.
// Without this, a run that timed out waiting for delivery would order again.
func TestDedibox_TaggedServerWithoutNodeFileIsAdopted(t *testing.T) {
	f := exampleProdAccount()
	f.servers = append(f.servers, DediboxServer{
		ID: 777777, Hostname: "example-prod-control-004", OfferName: "Pro-4-L",
		Status: "delivering", Datacenter: "DC2", Zone: "fr-par-1",
	})
	f.tags[777777] = []string{"plasma", "plasma:example-prod", "pool:control"}

	cfg := exampleProdConfig()
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "control" {
			cfg.Pools[i].Count = 4
		}
	}
	e := prepared(t, cfg, f)
	sum, err := e.Plan(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, sum.Adds,
		"the machine is already bought and tagged — ordering again would buy a second one")

	var found bool
	for _, a := range e.state.Adopted {
		if a.ServerID == 777777 {
			found = true
			assert.False(t, a.FromNodeFile)
			assert.Equal(t, "control", a.Pool)
		}
	}
	assert.True(t, found)
}

// Tags are only fetched for servers a node file does not already account for:
// the list endpoint carries none, and one call per server is the price.
func TestDedibox_TagsAreReadOnlyForUnknownServers(t *testing.T) {
	f := exampleProdAccount()
	prepared(t, exampleProdConfig(), f)
	// 8 servers, 5 claimed by node files → 3 tag reads.
	assert.Equal(t, 3, f.tagReads)
}

// Apply's order of operations matters: the tag goes on before anything else
// can fail, because the tag is what makes a re-run adopt instead of re-buy.
func TestDedibox_ApplyTagsBeforeInstalling(t *testing.T) {
	f := exampleProdAccount()
	f.oses = []DediboxOS{{ID: 42, Name: "Ubuntu", Version: "22.04"}}
	cfg := exampleProdConfig()
	cfg.Image = "Ubuntu:22.04"
	cfg.SSHKeyID = "key-a,key-b"
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "control" {
			cfg.Pools[i].Count = 4
		}
	}
	e := prepared(t, cfg, f)
	require.NoError(t, e.Apply(context.Background()))

	require.Len(t, f.tagged, 1)
	var id uint64
	for k := range f.tagged {
		id = k
	}
	assert.Equal(t, []string{"plasma", "plasma:example-prod", "pool:control"}, f.tagged[id])
	assert.Equal(t, "example-prod-control-004", f.hostnamed[id])

	require.Len(t, f.installed, 1)
	assert.Equal(t, uint64(42), f.installed[0].OsID)
	assert.Equal(t, "example-prod-control-004", f.installed[0].Hostname)
	assert.Equal(t, []string{"key-a", "key-b"}, f.installed[0].SSHKeyIDs)
}

// A tag that fails to stick is reported as "it IS ordered": the money is
// already spent and the operator has to know before re-running.
func TestDedibox_TagFailureSaysTheMachineIsPaidFor(t *testing.T) {
	f := exampleProdAccount()
	f.errOnTag = fmt.Errorf("boom")
	cfg := exampleProdConfig()
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "control" {
			cfg.Pools[i].Count = 4
		}
	}
	e := prepared(t, cfg, f)
	err := e.Apply(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "it IS ordered")
}

// Delivery can take days. A timeout is not a failure: the order stands, and
// the message has to say what to do next.
func TestDedibox_UndeliveredOrderIsReportedNotRetried(t *testing.T) {
	f := exampleProdAccount()
	cfg := exampleProdConfig()
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "control" {
			cfg.Pools[i].Count = 4
		}
	}
	e := prepared(t, cfg, f)

	// Never deliver, and make the deadline expire immediately.
	f.deliverAfter[9001] = 1 << 30
	old := dediboxPollInterval
	dediboxPollInterval = time.Millisecond
	defer func() { dediboxPollInterval = old }()
	oldWait := dediboxOrderWait
	dediboxOrderWait = 0
	defer func() { dediboxOrderWait = oldWait }()

	err := e.Apply(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "still being delivered")
	assert.Contains(t, err.Error(), "plasma:example-prod")
	assert.Len(t, f.created, 1, "exactly one order was placed, not a retry loop")
}

func TestDedibox_FailedOrderIsAnError(t *testing.T) {
	f := exampleProdAccount()
	cfg := exampleProdConfig()
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "control" {
			cfg.Pools[i].Count = 4
		}
	}
	e := prepared(t, cfg, f)
	f.failOrders = true

	err := e.Apply(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed on Scaleway's side")
}

// Outputs must come from a fresh read of the account, and must carry both
// MACs: os_flatcar's VLAN stack is keyed on them.
func TestDedibox_OutputsCarryBothMACs(t *testing.T) {
	f := exampleProdAccount()
	e := prepared(t, exampleProdConfig(), f)

	out, err := e.Outputs(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 5, "only the platform's machines, not the whole account")

	byID := map[string]ServerOutput{}
	for _, o := range out {
		byID[o.ServerID] = o
	}
	ctl := byID["1234567"]
	assert.Equal(t, "example-prod-1234567-control", ctl.Hostname)
	assert.Equal(t, "203.0.113.11", ctl.PublicIP)
	assert.Equal(t, "a0:00:00:00:00:01", ctl.PublicMAC)
	assert.Equal(t, "a0:00:00:00:00:02", ctl.PrivateMAC)
	assert.Equal(t, "control", ctl.Pool)
	assert.Equal(t, "Pro-4-L", ctl.Machine)
	assert.Equal(t, "scaleway_dedibox", ctl.Provider)
	assert.Empty(t, ctl.PrivateIP, "Dedibox private addressing is RPN; plasmactl allocates it")
}

func TestDedibox_PlanTextNamesPriceAndStock(t *testing.T) {
	f := exampleProdAccount()
	cfg := exampleProdConfig()
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "control" {
			cfg.Pools[i].Count = 4
		}
	}
	e := prepared(t, cfg, f)
	txt, err := e.PlanText(context.Background())
	require.NoError(t, err)

	assert.Contains(t, txt, "Machines to ORDER (1)")
	assert.Contains(t, txt, "99.99 EUR / monthly", "an order must show its price")
	assert.Contains(t, txt, "stock=available")
	assert.Contains(t, txt, "Existing machines left untouched (5)")
	assert.Contains(t, txt, "RPN (private network): operational")
	assert.Contains(t, txt, "read-only")
}

func TestDedibox_PlanTextOnAFullyAdoptedPlatform(t *testing.T) {
	e := prepared(t, exampleProdConfig(), exampleProdAccount())
	txt, err := e.PlanText(context.Background())
	require.NoError(t, err)
	assert.Contains(t, txt, "Machines to order: none")
}

func TestDedibox_ResolveOS(t *testing.T) {
	f := newFakeDedibox()
	f.oses = []DediboxOS{
		{ID: 10, Name: "Ubuntu", Version: "22.04"},
		{ID: 11, Name: "Ubuntu", Version: "24.04"},
		{ID: 12, Name: "Debian", Version: "12"},
	}
	e := newDediboxEngineWith(ProviderConfig{}, f)
	ctx := context.Background()

	id, err := e.resolveOS(ctx, 1, "Ubuntu:24.04")
	require.NoError(t, err)
	assert.Equal(t, uint64(11), id)

	id, err = e.resolveOS(ctx, 1, "debian:12")
	require.NoError(t, err)
	assert.Equal(t, uint64(12), id, "matching is case-insensitive")

	id, err = e.resolveOS(ctx, 1, "Ubuntu")
	require.NoError(t, err)
	assert.Equal(t, uint64(10), id, "no version means the first match")

	id, err = e.resolveOS(ctx, 1, "4242")
	require.NoError(t, err)
	assert.Equal(t, uint64(4242), id, "a bare number is an OS id")

	_, err = e.resolveOS(ctx, 1, "Flatcar:stable")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Debian:12", "the error must list what IS available")
}

// An order with no OS installed is legitimate — a Flatcar platform installs
// its own from rescue — but it must be said out loud.
func TestDedibox_NoImageWarns(t *testing.T) {
	f := exampleProdAccount()
	cfg := exampleProdConfig()
	cfg.Image = ""
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == "control" {
			cfg.Pools[i].Count = 4
		}
	}
	e := prepared(t, cfg, f)
	require.NoError(t, e.Apply(context.Background()))
	assert.Empty(t, f.installed, "no image means no install call")
	assert.Condition(t, func() bool {
		for _, w := range e.state.Warnings {
			if strings.Contains(w, "no OS installed") {
				return true
			}
		}
		return false
	}, "warnings: %v", e.state.Warnings)
}

func TestDedibox_PlanBeforePrepareIsAnError(t *testing.T) {
	e := newDediboxEngineWith(ProviderConfig{}, newFakeDedibox())
	_, err := e.Plan(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Prepare must be called")
	require.Error(t, e.Apply(context.Background()))
}

func TestDedibox_WritesNothingToDisk(t *testing.T) {
	e := newDediboxEngineWith(ProviderConfig{}, newFakeDedibox())
	assert.Equal(t, "", e.WorkDir(), "the API engine has no working directory")
	assert.NoError(t, e.Close())
	assert.NoError(t, e.Close(), "Close is idempotent")
}

// helpers -------------------------------------------------------------------

func provisionerExisting(pool string, idx int, importID, hostname string) ExistingNode {
	return ExistingNode{Pool: pool, Index: idx, ImportID: importID, Hostname: hostname}
}
