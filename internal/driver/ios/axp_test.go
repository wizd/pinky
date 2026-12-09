package ios

import "testing"

// iosctl orient lists the app's attributes by number (diag.go): keys that
// normKey made comparable are Go ints, which toInt read as 0, so attributes
// 21 and 129 never showed.
func TestToIntReadsNormalizedKeys(t *testing.T) {
	ad := axpDict{
		normKey(uint64(axpAttrFrame)):                 axpRect{W: 812, H: 375},
		normKey(int64(axpAttrApplicationOrientation)): uint64(3),
	}
	attrs := map[int]any{}
	for k, v := range ad {
		attrs[toInt(k)] = v
	}
	for _, a := range []int{axpAttrFrame, axpAttrApplicationOrientation} {
		if _, ok := attrs[a]; !ok {
			t.Errorf("attribute %d missing: %v", a, attrs)
		}
	}
}
