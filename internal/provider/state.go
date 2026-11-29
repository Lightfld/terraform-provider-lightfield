package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func decodeJSONObject(raw string) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader([]byte(raw)))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return nil, err
	}
	return object, nil
}

// Builds state straight from the API's JSON, driven by the schema's types, so each Read
// doesn't hand-map into nested value types.
func stateFromJSON(ctx context.Context, schema interface{ Type() attr.Type }, object map[string]any) (tftypes.Value, error) {
	return valueFromJSON(schema.Type().TerraformType(ctx), object)
}

// Matches API property names to attribute names: createdAt -> created_at, and system
// attributes $email -> _email (terraform names can't start with $). The system marker is kept so
// $email never collides with a custom attribute named email.
func normalizeName(name string) string {
	system := strings.HasPrefix(name, "$") || strings.HasPrefix(name, "_")
	normalized := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, name)
	if system {
		return "$" + normalized
	}
	return normalized
}

func valueFromJSON(typ tftypes.Type, value any) (tftypes.Value, error) {
	if value == nil {
		return tftypes.NewValue(typ, nil), nil
	}

	switch {
	case typ.Is(tftypes.String):
		if s, ok := value.(string); ok {
			return tftypes.NewValue(typ, s), nil
		}
		return tftypes.NewValue(typ, fmt.Sprint(value)), nil

	case typ.Is(tftypes.Number):
		number, ok := value.(json.Number)
		if !ok {
			return tftypes.Value{}, fmt.Errorf("expected number, got %T", value)
		}
		float, _, err := big.ParseFloat(number.String(), 10, 512, big.ToNearestEven)
		if err != nil {
			return tftypes.Value{}, err
		}
		return tftypes.NewValue(typ, float), nil

	case typ.Is(tftypes.Bool):
		b, ok := value.(bool)
		if !ok {
			return tftypes.Value{}, fmt.Errorf("expected bool, got %T", value)
		}
		return tftypes.NewValue(typ, b), nil

	case typ.Is(tftypes.Object{}):
		object, ok := value.(map[string]any)
		if !ok {
			return tftypes.Value{}, fmt.Errorf("expected object, got %T", value)
		}
		byNormalizedName := make(map[string]any, len(object))
		for name, v := range object {
			byNormalizedName[normalizeName(name)] = v
		}
		attributeTypes := typ.(tftypes.Object).AttributeTypes
		attributes := make(map[string]tftypes.Value, len(attributeTypes))
		for name, attributeType := range attributeTypes {
			attribute, err := valueFromJSON(attributeType, byNormalizedName[normalizeName(name)])
			if err != nil {
				return tftypes.Value{}, fmt.Errorf("%s: %w", name, err)
			}
			attributes[name] = attribute
		}
		return tftypes.NewValue(typ, attributes), nil

	case typ.Is(tftypes.List{}), typ.Is(tftypes.Set{}):
		items, ok := value.([]any)
		if !ok {
			return tftypes.Value{}, fmt.Errorf("expected array, got %T", value)
		}
		var elementType tftypes.Type
		if list, isList := typ.(tftypes.List); isList {
			elementType = list.ElementType
		} else {
			elementType = typ.(tftypes.Set).ElementType
		}
		elements := make([]tftypes.Value, len(items))
		for i, item := range items {
			element, err := valueFromJSON(elementType, item)
			if err != nil {
				return tftypes.Value{}, fmt.Errorf("[%d]: %w", i, err)
			}
			elements[i] = element
		}
		return tftypes.NewValue(typ, elements), nil

	case typ.Is(tftypes.Map{}):
		object, ok := value.(map[string]any)
		if !ok {
			return tftypes.Value{}, fmt.Errorf("expected object, got %T", value)
		}
		elementType := typ.(tftypes.Map).ElementType
		elements := make(map[string]tftypes.Value, len(object))
		for key, item := range object {
			element, err := valueFromJSON(elementType, item)
			if err != nil {
				return tftypes.Value{}, fmt.Errorf("%s: %w", key, err)
			}
			elements[key] = element
		}
		return tftypes.NewValue(typ, elements), nil
	}

	return tftypes.Value{}, fmt.Errorf("unsupported type %s", typ)
}
