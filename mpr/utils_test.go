package mpr

import (
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// A manually bent microflow flow line stores its bend coordinates as int64
// list items (Microflows$OrthogonalPath.SegmentPositions). Converting such a
// unit used to panic with "interface {} is int64, not primitive.M".
func TestBsonToMapPrimitiveListItems(t *testing.T) {
	data := bson.M{
		"Line": bson.M{
			"$Type":            "Microflows$OrthogonalPath",
			"SegmentPositions": bson.A{int32(1), int64(525), int64(281)},
		},
		"Roles":  bson.A{int32(1), "Module.Role"},
		"Nested": bson.A{int32(2), bson.M{"Name": "a"}, bson.A{int32(1), int64(3)}},
		"Mixed":  bson.A{int32(1), 1.5, true, nil},
	}

	got := bsonToMap(data)

	line := got["Line"].(map[string]interface{})
	if want := []interface{}{int64(525), int64(281)}; !reflect.DeepEqual(line["SegmentPositions"], want) {
		t.Errorf("SegmentPositions = %#v, want %#v", line["SegmentPositions"], want)
	}
	if want := []interface{}{"Module.Role"}; !reflect.DeepEqual(got["Roles"], want) {
		t.Errorf("Roles = %#v, want %#v", got["Roles"], want)
	}
	wantNested := []interface{}{map[string]interface{}{"Name": "a"}, []interface{}{int64(3)}}
	if !reflect.DeepEqual(got["Nested"], wantNested) {
		t.Errorf("Nested = %#v, want %#v", got["Nested"], wantNested)
	}
	if want := []interface{}{1.5, true, nil}; !reflect.DeepEqual(got["Mixed"], want) {
		t.Errorf("Mixed = %#v, want %#v", got["Mixed"], want)
	}
}
