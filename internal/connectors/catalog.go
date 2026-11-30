// Package connectors describes the integrations StockSlip offers. The public
// /connectors pages are generated from Catalog.
package connectors

// Status says whether users can use a connector today.
type Status string

const (
	Available  Status = "available"
	InDesign   Status = "design"
	ComingSoon Status = "coming_soon"
)

// Label is the status text shown to visitors.
func (s Status) Label() string {
	switch s {
	case Available:
		return "Available"
	case ComingSoon:
		return "Coming soon"
	default:
		return "In design"
	}
}

// Feature is one thing a connector moves between systems.
type Feature struct {
	Name   string
	Detail string
}

// Step is one instruction. Code may contain {base}, replaced with the site URL.
type Step struct {
	Title string
	Text  string
	Code  string
}

// Download is a file that exists and can be fetched now.
type Download struct {
	Label string
	URL   string
}

// Connector is one catalog entry.
type Connector struct {
	Slug         string
	Name         string
	Status       Status
	Summary      string
	Requirements []string
	Features     []Feature
	Steps        []Step
	Downloads    []Download
	Limits       []string
}

// Ready reports whether the connector can be used today.
func (c Connector) Ready() bool { return c.Status == Available }

// Catalog lists connectors in display order.
var Catalog = []Connector{
	{
		Slug:    "rest-api",
		Name:    "REST API",
		Status:  Available,
		Summary: "Connect your own system: send warehouses, suppliers, products and stock to StockSlip, and read finished documents.",
		Requirements: []string{
			"An admin account in your StockSlip workspace",
			"A program or integration tool that can send HTTPS requests",
		},
		Features: []Feature{
			{"Into StockSlip", "Warehouses, suppliers, products, prices and stock"},
			{"Out of StockSlip", "Purchase Orders, Goods In and Inventory Counts"},
		},
		Steps: []Step{
			{Title: "Create an API key", Text: "In the Control Panel open Settings, then API Keys. Choose read write if your system will send data. The key is shown once."},
			{Title: "Check the connection", Text: "List your warehouses.", Code: `curl -sS "{base}/api/v1/warehouses" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN"`},
			{Title: "Send a product", Text: "Always include a barcode.", Code: `curl -sS -X POST "{base}/api/v1/products" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"product_id":"SKU-1","barcode":"2000000000015","name":"Example","sell_price":9.90,"stock_qty":5}'`},
			{Title: "Read posted Goods In", Text: "Keep a list of the document IDs you have already processed, and use those with status posted.", Code: `curl -sS "{base}/api/v1/batches?doc_type=goods_in" \
  -H "Authorization: Bearer $STOCKSLIP_TOKEN"`},
		},
		Downloads: []Download{{"OpenAPI 3.1 specification (JSON)", "/api/v1/openapi.json"}},
		Limits: []string{
			"This API sends products one at a time. For bulk synchronisation use the connector API, described in Build a connector.",
			"Documents cannot be filtered by status or marked as received.",
		},
	},
	{
		Slug:    "ivend-retail",
		Name:    "iVend Retail 6.6",
		Status:  InDesign,
		Summary: "Keep StockSlip up to date with your iVend products, prices and stock, and bring scanned documents back into iVend as CSV files.",
		Requirements: []string{
			"iVend Retail version 6.6 (other versions are not supported)",
			"A Windows PC on your network that can reach the iVend database",
			"A SQL Server login that can only read the iVend database",
			"Access to the iVend Management Console, to import documents",
		},
		Features: []Feature{
			{"iVend to StockSlip", "Warehouses, vendors, products, prices and stock. iVend stays the master for stock and prices"},
			{"Goods In", "CSV file with item code or barcode and quantity, for Goods Receipt or Goods Receipt PO. You can already download this file from a posted Goods In in the Control Panel, without a connector. It is not yet tested with iVend"},
			{"Inventory Counts", "CSV file for Inventory Counting, format still to be confirmed"},
			{"Purchase Orders", "File import not yet confirmed in iVend"},
			{"Live stock and price on scan", "Planned for a later release"},
		},
		Steps: []Step{
			{Title: "Install the connector", Text: "It runs as a service next to iVend, reads products, prices and stock from the database, and sends them to StockSlip."},
			{Title: "Scan in StockSlip", Text: "Check prices, receive goods and count stock from your phone."},
			{Title: "Import into iVend", Text: "The connector saves each document as a CSV file. Import it on the matching Management Console screen."},
		},
	},
	{
		Slug:    "sap-b1",
		Name:    "SAP Business One (SAP B1)",
		Status:  ComingSoon,
		Summary: "Coming soon — sync items, warehouses, suppliers, price lists and stock levels from SAP Business One into StockSlip, and return Goods Receipt and Inventory Counting documents.",
		Requirements: []string{
			"SAP Business One (Service Layer or read-only database access)",
			"Coming soon — contact us if you would like early access",
		},
		Features: []Feature{
			{"SAP B1 to StockSlip", "Warehouses, business partners (vendors), items, barcodes, price lists and warehouse stock"},
			{"StockSlip to SAP B1", "Goods Receipt PO, Purchase Orders and Inventory Counting"},
		},
	},
	{
		Slug:    "odoo",
		Name:    "Odoo",
		Status:  ComingSoon,
		Summary: "Coming soon — connect Odoo Inventory and Purchasing with StockSlip for fast mobile barcode price checks, goods receiving and cycle counts.",
		Requirements: []string{
			"Odoo Online or self-hosted Odoo (Inventory & Purchase modules)",
			"Coming soon — contact us if you would like early access",
		},
		Features: []Feature{
			{"Odoo to StockSlip", "Warehouses, vendors, products, barcodes, pricelists, costs and on-hand stock"},
			{"StockSlip to Odoo", "Purchase receipts, stock adjustments and inventory counts"},
		},
	},
}

// Find returns the catalog entry with the given slug.
func Find(slug string) (Connector, bool) {
	for _, c := range Catalog {
		if c.Slug == slug {
			return c, true
		}
	}
	return Connector{}, false
}
