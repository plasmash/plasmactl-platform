package provisioner

import (
	"context"
	"fmt"

	dedibox "github.com/scaleway/scaleway-sdk-go/api/dedibox/v1"
	"github.com/scaleway/scaleway-sdk-go/scw"
)

// dediboxSDKClient is the only part of the Dedibox engine that touches the
// network. It translates the official SDK's types into the engine's plain
// ones, so the ordering logic can be tested without an account.
type dediboxSDKClient struct {
	api  *dedibox.API
	rpn  *dedibox.RpnAPI
	zone scw.Zone
	proj string
}

// newDediboxSDKClient builds an SDK client from resolved credentials.
//
// Scaleway's API authenticates with an IAM API key: an access key and a
// secret key. The single-token shape that plasmactl v1 platforms carry is an
// online.net token, which this API does not accept, so it is rejected here
// with an explanation rather than passed through to fail as a 401 several
// calls later.
func newDediboxSDKClient(cfg ProviderConfig) (*dediboxSDKClient, error) {
	if cfg.ScalewayAccessKey == "" || cfg.ScalewaySecretKey == "" {
		return nil, fmt.Errorf(
			"dedibox: needs a Scaleway IAM API key (access key + secret key).\n" +
				"The single api.token form in platform.yaml is an online.net token from plasmactl v1; " +
				"the Dedibox API does not accept it. Create an IAM application with an API key and set " +
				"infrastructure.api.access_key / secret_key")
	}

	zone := scw.Zone(cfg.Zone)
	if zone == "" {
		// Dedibox lives in fr-par. Defaulting is better than failing: a v1
		// platform.yaml may carry a datacenter name in `region` and nothing
		// in `zone`.
		zone = scw.ZoneFrPar1
	}

	opts := []scw.ClientOption{
		scw.WithAuth(cfg.ScalewayAccessKey, cfg.ScalewaySecretKey),
		scw.WithDefaultZone(zone),
		scw.WithUserAgent("plasmactl"),
	}
	if cfg.ProjectID != "" {
		opts = append(opts, scw.WithDefaultProjectID(cfg.ProjectID))
	}

	client, err := scw.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("dedibox: building the Scaleway client: %w", err)
	}

	return &dediboxSDKClient{
		api:  dedibox.NewAPI(client),
		rpn:  dedibox.NewRpnAPI(client),
		zone: zone,
		proj: cfg.ProjectID,
	}, nil
}

func (c *dediboxSDKClient) ListServers(ctx context.Context) ([]DediboxServer, error) {
	resp, err := c.api.ListServers(&dedibox.ListServersRequest{Zone: c.zone},
		scw.WithContext(ctx), scw.WithAllPages())
	if err != nil {
		return nil, err
	}
	out := make([]DediboxServer, 0, len(resp.Servers))
	for _, s := range resp.Servers {
		if s == nil {
			continue
		}
		pubMAC, privMAC, pubIP := splitInterfaces(s.Interfaces)
		out = append(out, DediboxServer{
			ID:         s.ID,
			Hostname:   s.Hostname,
			OfferName:  s.OfferName,
			Status:     string(s.Status),
			Datacenter: s.DatacenterName,
			Zone:       string(s.Zone),
			PublicIP:   pubIP,
			PublicMAC:  pubMAC,
			PrivateMAC: privMAC,
			// Tags deliberately absent: the list endpoint returns summaries,
			// which carry none. The engine asks for them per server.
		})
	}
	return out, nil
}

// splitInterfaces picks the public and private NIC out of a server's
// interface list.
//
// A Dedibox bare-metal node has two physical ("normal") interfaces: one
// carrying the public address, one cabled to the RPN and therefore with no
// address of its own. IPMI and virtual interfaces are not ours to touch. The
// one with an IPv4 is the public NIC; the first other normal interface is the
// private one.
func splitInterfaces(ifaces []*dedibox.NetworkInterface) (publicMAC, privateMAC, publicIP string) {
	var normals []*dedibox.NetworkInterface
	for _, i := range ifaces {
		if i == nil || i.Type != dedibox.NetworkInterfaceInterfaceTypeNormal {
			continue
		}
		normals = append(normals, i)
	}
	for _, i := range normals {
		for _, ip := range i.IPs {
			if ip == nil || ip.Version != dedibox.IPVersionIPv4 || ip.Address == nil {
				continue
			}
			if publicIP == "" {
				publicIP = ip.Address.String()
				publicMAC = i.Mac
			}
		}
	}
	for _, i := range normals {
		if i.Mac != "" && i.Mac != publicMAC {
			privateMAC = i.Mac
			break
		}
	}
	return publicMAC, privateMAC, publicIP
}

func (c *dediboxSDKClient) ServerTags(ctx context.Context, serverID uint64) ([]string, error) {
	s, err := c.api.GetServer(&dedibox.GetServerRequest{Zone: c.zone, ServerID: serverID},
		scw.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	return s.Tags, nil
}

func (c *dediboxSDKClient) ListOffers(ctx context.Context) ([]DediboxOffer, error) {
	resp, err := c.api.ListOffers(&dedibox.ListOffersRequest{Zone: c.zone},
		scw.WithContext(ctx), scw.WithAllPages())
	if err != nil {
		return nil, err
	}
	out := make([]DediboxOffer, 0, len(resp.Offers))
	for _, o := range resp.Offers {
		if o == nil || o.ServerInfo == nil {
			// Offers also cover failover IPs, bandwidth, licences and service
			// levels. Only server offers can be a pool's machine.
			continue
		}
		d := DediboxOffer{
			ID:                o.ID,
			Name:              o.Name,
			Price:             formatMoney(o.Pricing, string(o.PaymentFrequency)),
			Stock:             string(o.ServerInfo.Stock),
			StockByDatacenter: map[string]string{},
		}
		for dc, st := range o.ServerInfo.StockByDatacenter {
			d.StockByDatacenter[dc] = string(st)
		}
		out = append(out, d)
	}
	return out, nil
}

func formatMoney(m *scw.Money, frequency string) string {
	if m == nil {
		return "price unknown"
	}
	s := m.String()
	if frequency != "" {
		s += " / " + frequency
	}
	return s
}

func (c *dediboxSDKClient) ListOS(ctx context.Context, serverID uint64) ([]DediboxOS, error) {
	resp, err := c.api.ListOS(&dedibox.ListOSRequest{Zone: c.zone, ServerID: serverID},
		scw.WithContext(ctx), scw.WithAllPages())
	if err != nil {
		return nil, err
	}
	out := make([]DediboxOS, 0, len(resp.Os))
	for _, o := range resp.Os {
		if o == nil {
			continue
		}
		out = append(out, DediboxOS{ID: o.ID, Name: o.Name, Version: o.Version})
	}
	return out, nil
}

func (c *dediboxSDKClient) FailoverIPQuota(ctx context.Context) (int, int, error) {
	resp, err := c.api.GetRemainingQuota(&dedibox.GetRemainingQuotaRequest{Zone: c.zone},
		scw.WithContext(ctx))
	if err != nil {
		return 0, 0, err
	}
	return int(resp.FailoverIPRemainingQuota), int(resp.FailoverIPQuota), nil
}

func (c *dediboxSDKClient) RPNStatus(ctx context.Context) (string, error) {
	resp, err := c.rpn.GetRpnStatus(&dedibox.RpnAPIGetRpnStatusRequest{},
		scw.WithContext(ctx))
	if err != nil {
		return "", err
	}
	s := string(resp.Status)
	if resp.OperationsLeft != nil && *resp.OperationsLeft > 0 {
		s = fmt.Sprintf("%s (%d operations left)", s, *resp.OperationsLeft)
	}
	return s, nil
}

func (c *dediboxSDKClient) CreateServer(ctx context.Context, offerID uint64, datacenter string) (DediboxOrder, error) {
	req := &dedibox.CreateServerRequest{
		Zone:      c.zone,
		OfferID:   offerID,
		ProjectID: c.proj,
	}
	if datacenter != "" {
		dc := datacenter
		req.DatacenterName = &dc
	}
	svc, err := c.api.CreateServer(req, scw.WithContext(ctx))
	if err != nil {
		return DediboxOrder{}, err
	}
	return orderFromService(svc), nil
}

func (c *dediboxSDKClient) GetOrder(ctx context.Context, serviceID uint64) (DediboxOrder, error) {
	svc, err := c.api.GetService(&dedibox.GetServiceRequest{Zone: c.zone, ServiceID: serviceID},
		scw.WithContext(ctx))
	if err != nil {
		return DediboxOrder{}, err
	}
	return orderFromService(svc), nil
}

// orderFromService maps a Dedibox Service — which is what an order is — onto
// the engine's order type. ResourceID is the delivered server's id and is nil
// until the machine exists.
func orderFromService(svc *dedibox.Service) DediboxOrder {
	if svc == nil {
		return DediboxOrder{}
	}
	o := DediboxOrder{
		ServiceID: svc.ID,
		Status:    string(svc.ProvisioningStatus),
	}
	if svc.ResourceID != nil {
		o.ServerID = *svc.ResourceID
	}
	return o
}

func (c *dediboxSDKClient) GetServer(ctx context.Context, serverID uint64) (DediboxServer, error) {
	s, err := c.api.GetServer(&dedibox.GetServerRequest{Zone: c.zone, ServerID: serverID},
		scw.WithContext(ctx))
	if err != nil {
		return DediboxServer{}, err
	}
	pubMAC, privMAC, pubIP := splitInterfaces(s.Interfaces)
	offerName := ""
	if s.Offer != nil {
		offerName = s.Offer.Name
	}
	dc := ""
	if s.Location != nil {
		dc = s.Location.DatacenterName
	}
	return DediboxServer{
		ID:         s.ID,
		Hostname:   s.Hostname,
		OfferName:  offerName,
		Status:     string(s.Status),
		Datacenter: dc,
		Zone:       string(s.Zone),
		Tags:       s.Tags,
		PublicIP:   pubIP,
		PublicMAC:  pubMAC,
		PrivateMAC: privMAC,
	}, nil
}

func (c *dediboxSDKClient) SetHostname(ctx context.Context, serverID uint64, hostname string) error {
	h := hostname
	_, err := c.api.UpdateServer(&dedibox.UpdateServerRequest{
		Zone:     c.zone,
		ServerID: serverID,
		Hostname: &h,
	}, scw.WithContext(ctx))
	return err
}

func (c *dediboxSDKClient) SetTags(ctx context.Context, serverID uint64, tags []string) error {
	_, err := c.api.UpdateServerTags(&dedibox.UpdateServerTagsRequest{
		Zone:     c.zone,
		ServerID: serverID,
		Tags:     tags,
	}, scw.WithContext(ctx))
	return err
}

func (c *dediboxSDKClient) InstallServer(ctx context.Context, spec DediboxInstall) error {
	req := &dedibox.InstallServerRequest{
		Zone:      c.zone,
		ServerID:  spec.ServerID,
		OsID:      spec.OsID,
		Hostname:  spec.Hostname,
		SSHKeyIDs: spec.SSHKeyIDs,
	}
	_, err := c.api.InstallServer(req, scw.WithContext(ctx))
	return err
}

// assert the adapter satisfies the port at compile time.
var _ dediboxAPI = (*dediboxSDKClient)(nil)
