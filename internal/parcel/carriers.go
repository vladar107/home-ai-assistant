package parcel

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var numberPattern = regexp.MustCompile(`^[A-Z0-9]{8,35}$`)

func NormalizeNumber(value string) (string, bool) {
	value = strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(value))
	return value, numberPattern.MatchString(value)
}

type Carrier struct {
	ID   string
	Name string
	// A subdomain matches too.
	Domains []string
	// Several carriers can share a number, so a match only suggests a carrier.
	Patterns     []*regexp.Regexp
	LinkTemplate string
	// Used only for a postcode of PostcodePattern's shape, since the template belongs to one
	// country.
	PostcodeLinkTemplate string
	PostcodePattern      *regexp.Regexp
	OrderLinkTemplate    string
}

func (c Carrier) Link(number string) string {
	if normalised, ok := NormalizeNumber(number); c.LinkTemplate == "" || !ok || normalised != number {
		return ""
	}
	return strings.ReplaceAll(c.LinkTemplate, "{number}", url.PathEscape(number))
}

func (c Carrier) LinkFor(number, postcode string) string {
	postcode = strings.ToUpper(strings.Join(strings.Fields(postcode), ""))
	normalised, ok := NormalizeNumber(number)
	if c.PostcodeLinkTemplate == "" || c.PostcodePattern == nil || !ok || normalised != number || !c.PostcodePattern.MatchString(postcode) {
		return c.Link(number)
	}
	return fillLink(c.PostcodeLinkTemplate, map[string]string{"{number}": number, "{postcode}": postcode})
}

func fillLink(template string, values map[string]string) string {
	path, query, hasQuery := strings.Cut(template, "?")
	var pathValues, queryValues []string
	for placeholder, value := range values {
		pathValues = append(pathValues, placeholder, url.PathEscape(value))
		queryValues = append(queryValues, placeholder, url.QueryEscape(value))
	}
	filled := strings.NewReplacer(pathValues...).Replace(path)
	if hasQuery {
		filled += "?" + strings.NewReplacer(queryValues...).Replace(query)
	}
	return filled
}

func (c Carrier) OrderLink(order, sender string) string {
	if c.OrderLinkTemplate == "" || order == "" || strings.Trim(order, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return ""
	}
	domain := strings.ToLower(strings.TrimSpace(sender))
	if at := strings.LastIndex(domain, "@"); at >= 0 {
		domain = domain[at+1:]
	}
	domain = strings.TrimSuffix(strings.TrimSuffix(domain, ">"), ".")
	for _, known := range c.Domains {
		if domain == known || strings.HasSuffix(domain, "."+known) {
			return strings.NewReplacer("{host}", known, "{order}", url.QueryEscape(order)).Replace(c.OrderLinkTemplate)
		}
	}
	return ""
}

type Carriers []Carrier

const ShopID = "amazon"

var dutchPostcode = regexp.MustCompile(`^[0-9]{4}[A-Z]{2}$`)

// A template is left empty where the carrier's public tracking address is not certain.
func DefaultCarriers() Carriers {
	return Carriers{
		{
			ID: "postnl", Name: "PostNL", Domains: []string{"postnl.nl"},
			Patterns:     []*regexp.Regexp{regexp.MustCompile(`^3S[A-Z0-9]{11,13}$`), regexp.MustCompile(`^[A-Z]{2}[0-9]{9}NL$`)},
			LinkTemplate: "https://postnl.nl/tracktrace/?B={number}&D=NL&T=C",
			// The form the carrier's own integration hands out.
			PostcodeLinkTemplate: "https://jouw.postnl.nl/track-and-trace/{number}-NL-{postcode}", PostcodePattern: dutchPostcode,
		},
		{
			ID: "dhl_nl", Name: "DHL Parcel", Domains: []string{"dhlparcel.nl", "dhlecommerce.nl"},
			Patterns:     []*regexp.Regexp{regexp.MustCompile(`^JVGL[0-9]{16,20}$`), regexp.MustCompile(`^3S[A-Z0-9]{11,13}$`)},
			LinkTemplate: "https://my.dhlecommerce.nl/home/tracktrace/{number}",
		},
		{
			ID: "dhl", Name: "DHL Express", Domains: []string{"dhl.com", "dhl.nl"},
			Patterns:     []*regexp.Regexp{regexp.MustCompile(`^[0-9]{10}$`), regexp.MustCompile(`^JJD[0-9]{18}$`)},
			LinkTemplate: "https://www.dhl.com/nl-en/home/tracking.html?tracking-id={number}",
		},
		{
			ID: "dpd", Name: "DPD", Domains: []string{"dpd.com", "dpd.nl", "dpd.de", "dpdgroup.com"},
			Patterns:     []*regexp.Regexp{regexp.MustCompile(`^[0-9]{14}$`)},
			LinkTemplate: "https://tracking.dpd.de/status/en_US/parcel/{number}",
		},
		{
			ID: "gls", Name: "GLS", Domains: []string{"gls-group.eu", "gls-group.com", "gls-netherlands.com", "gls-info.nl"},
			// Its 14-digit parcel numbers look like DPD's, so mail settles them by the carrier it names.
			Patterns:     []*regexp.Regexp{regexp.MustCompile(`^[0-9]{11,12}$`), regexp.MustCompile(`^[0-9]{14}$`)},
			LinkTemplate: "https://gls-group.com/EU/en/parcel-tracking?match={number}",
			// The Dutch tracker, as the carrier's integration builds it.
			PostcodeLinkTemplate: "https://www.gls-info.nl/tracking?trackid={number}&zipcode={postcode}", PostcodePattern: dutchPostcode,
		},
		{
			ID: "ups", Name: "UPS", Domains: []string{"ups.com"},
			Patterns:     []*regexp.Regexp{regexp.MustCompile(`^1Z[A-Z0-9]{16}$`)},
			LinkTemplate: "https://www.ups.com/track?tracknum={number}",
		},
		{
			ID: "fedex", Name: "FedEx", Domains: []string{"fedex.com"},
			Patterns:     []*regexp.Regexp{regexp.MustCompile(`^([0-9]{12}|[0-9]{15})$`)},
			LinkTemplate: "https://www.fedex.com/fedextrack/?trknbr={number}",
		},
		{
			ID: ShopID, Name: "Amazon", Domains: []string{"amazon.nl", "amazon.com", "amazon.de", "amazon.co.uk", "amazon.fr", "amazon.es", "amazon.it"},
			Patterns:          []*regexp.Regexp{regexp.MustCompile(`^TBA[0-9]{12}$`)},
			OrderLinkTemplate: "https://www.{host}/gp/your-account/order-details?orderID={order}",
		},
	}
}

func (c Carriers) ByID(id string) (Carrier, bool) {
	for _, carrier := range c {
		if carrier.ID == id {
			return carrier, true
		}
	}
	return Carrier{}, false
}

func (c Carriers) BySender(address string) (Carrier, bool) {
	domain := strings.ToLower(strings.TrimSpace(address))
	if at := strings.LastIndex(domain, "@"); at >= 0 {
		domain = domain[at+1:]
	}
	domain = strings.TrimSuffix(strings.TrimSuffix(domain, ">"), ".")
	for _, carrier := range c {
		for _, known := range carrier.Domains {
			if domain == known || strings.HasSuffix(domain, "."+known) {
				return carrier, true
			}
		}
	}
	return Carrier{}, false
}

func (c Carriers) Detect(number string) []Carrier {
	var found []Carrier
	for _, carrier := range c {
		for _, pattern := range carrier.Patterns {
			if pattern.MatchString(number) {
				found = append(found, carrier)
				break
			}
		}
	}
	return found
}

// A number several carriers can share always stands under one of them, never under "other".
func (c Carriers) Settle(carrier, number string) string {
	detected := c.Detect(number)
	if len(detected) < 2 || slices.ContainsFunc(detected, func(found Carrier) bool { return found.ID == carrier }) {
		return carrier
	}
	return detected[0].ID
}

// Mail can only guess between carriers that share a number's pattern, so such a number is the same
// parcel whichever of them a source names.
func (c Carriers) Twins(carrier, number string) []string {
	detected := c.Detect(number)
	if len(detected) < 2 {
		return []string{carrier}
	}
	twins := []string{carrier}
	for _, found := range detected {
		if found.ID != carrier {
			twins = append(twins, found.ID)
		}
	}
	return twins
}

func (c Carriers) Domains() []string {
	var domains []string
	for _, carrier := range c {
		domains = append(domains, carrier.Domains...)
	}
	return domains
}
