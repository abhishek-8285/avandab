package orderintake

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"transport-app/internal/masterimport"
)

// Mapping is one source template: canonical field -> source paths, highest
// priority first. A path is a dot-separated JSON path ("order.customer") or a
// CSV column name; list indexes are numeric ("attachments.0.filename").
type Mapping map[string][]string

// DefaultMapping returns the built-in template for a channel. API JSON keeps
// its natural keys; CSV headers are normalized (letters/digits only); email
// reads the mail envelope and `key: value` lines parsed out of the body.
func DefaultMapping(channel string) Mapping {
	switch channel {
	case ChannelAPI:
		return Mapping{
			"external_reference":      {"external_reference", "order_id", "order_number", "reference"},
			"customer":                {"customer", "customer_name", "party", "party_name"},
			"customer_id":             {"customer_id"},
			"consignor":               {"consignor", "shipper", "pickup_party"},
			"consignee":               {"consignee", "receiver", "drop_party"},
			"pickup_address":          {"pickup_address", "origin", "pickup", "from_address"},
			"drop_address":            {"drop_address", "destination", "drop", "to_address"},
			"cargo_description":       {"cargo_description", "cargo", "goods", "material"},
			"weight_kg":               {"weight_kg", "weight", "gross_weight"},
			"quantity":                {"quantity", "qty", "packages"},
			"declared_value":          {"declared_value", "value", "invoice_value", "amount"},
			"requested_pickup_date":   {"requested_pickup_date", "pickup_date", "ship_date"},
			"requested_delivery_date": {"requested_delivery_date", "delivery_date", "due_date"},
			"priority":                {"priority", "urgency"},
			"route_id":                {"route_id"},
			"vehicle_type":            {"vehicle_type", "vehicle_category"},
			"notes":                   {"notes", "remarks", "instructions"},
		}
	case ChannelCSV:
		return Mapping{
			"external_reference":      {"externalreference", "orderid", "orderno", "reference", "refno", "ponumber"},
			"customer":                {"customer", "customername", "party", "partyname", "consignee"},
			"customer_id":             {"customerid"},
			"consignor":               {"consignor", "shipper", "fromparty"},
			"consignee":               {"consignee", "receiver", "toparty"},
			"pickup_address":          {"pickupaddress", "origin", "from", "fromaddress", "pickuplocation"},
			"drop_address":            {"dropaddress", "destination", "to", "toaddress", "deliverylocation"},
			"cargo_description":       {"cargodescription", "cargo", "goods", "material", "description"},
			"weight_kg":               {"weightkg", "weight", "grossweight"},
			"quantity":                {"quantity", "qty", "packages", "nos"},
			"declared_value":          {"declaredvalue", "value", "invoicevalue", "amount"},
			"requested_pickup_date":   {"requestedpickupdate", "pickupdate", "shipdate", "pickupdate"},
			"requested_delivery_date": {"requesteddeliverydate", "deliverydate", "duedate"},
			"priority":                {"priority", "urgency"},
			"route_id":                {"routeid"},
			"vehicle_type":            {"vehicletype", "vehiclecategory"},
			"notes":                   {"notes", "remarks", "instructions"},
		}
	case ChannelEmail:
		return Mapping{
			"external_reference":      {"subject", "body_fields.orderno", "body_fields.reference"},
			"customer":                {"body_fields.customer", "from"},
			"customer_id":             {"body_fields.customerid"},
			"consignor":               {"body_fields.consignor", "body_fields.shipper"},
			"consignee":               {"body_fields.consignee", "body_fields.receiver"},
			"pickup_address":          {"body_fields.pickupaddress", "body_fields.pickup", "body_fields.origin"},
			"drop_address":            {"body_fields.dropaddress", "body_fields.drop", "body_fields.destination"},
			"cargo_description":       {"body_fields.cargodescription", "body_fields.cargo", "body_fields.goods"},
			"weight_kg":               {"body_fields.weightkg", "body_fields.weight"},
			"quantity":                {"body_fields.quantity", "body_fields.qty"},
			"declared_value":          {"body_fields.declaredvalue", "body_fields.value"},
			"requested_pickup_date":   {"body_fields.requestedpickupdate", "body_fields.pickupdate"},
			"requested_delivery_date": {"body_fields.requesteddeliverydate", "body_fields.deliverydate"},
			"priority":                {"body_fields.priority", "body_fields.urgency"},
			"route_id":                {"body_fields.routeid"},
			"vehicle_type":            {"body_fields.vehicletype"},
			"notes":                   {"body", "body_fields.notes"},
		}
	}
	return nil
}

// Validate checks every mapping target against the canonical catalog.
func (m Mapping) Validate() error {
	if len(m) == 0 {
		return fmt.Errorf("%w: mapping template is empty", ErrInvalid)
	}
	for field, paths := range m {
		if _, ok := FieldByName(field); !ok {
			return fmt.Errorf("%w: unknown canonical field %q", ErrInvalid, field)
		}
		for _, p := range paths {
			if strings.TrimSpace(p) == "" {
				return fmt.Errorf("%w: empty source path for %q", ErrInvalid, field)
			}
		}
	}
	return nil
}

// MapPayload applies the template to one raw record. The first path with a
// non-empty value wins, so templates encode source precedence explicitly.
func MapPayload(m Mapping, payload map[string]any) map[string]string {
	out := map[string]string{}
	for field, paths := range m {
		for _, p := range paths {
			if v, ok := lookupPath(payload, p); ok && strings.TrimSpace(v) != "" {
				out[field] = strings.TrimSpace(v)
				break
			}
		}
	}
	return out
}

// lookupPath walks a decoded JSON value: maps by key, lists by numeric index.
func lookupPath(payload map[string]any, path string) (string, bool) {
	var cur any = payload
	for _, part := range strings.Split(path, ".") {
		switch node := cur.(type) {
		case map[string]any:
			v, ok := node[part]
			if !ok {
				return "", false
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(node) {
				return "", false
			}
			cur = node[i]
		default:
			return "", false
		}
	}
	switch v := cur.(type) {
	case string:
		return v, true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case json.Number:
		return v.String(), true
	case bool:
		return strconv.FormatBool(v), true
	case nil:
		return "", false
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return "", false
		}
		return string(b), true
	}
}

// NormalizeHeader is the shared header normalizer (lowercase letters and
// digits only) used for CSV columns and email body keys.
func NormalizeHeader(h string) string { return masterimport.NormalizeHeader(h) }
