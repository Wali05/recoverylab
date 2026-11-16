package strictjson

import "testing"

func TestRejectDuplicateKeys(t *testing.T) {
	for input, ok := range map[string]bool{
		`{"a":1,"b":{"a":2}}`:             true, // the same name at different depths is fine
		`[{"a":1},{"a":2}]`:               true,
		`"text"`:                          true,
		`{"a":1,"a":2}`:                   false,
		`{"x":{"b":1,"b":1}}`:             false,
		`[{"a":1},{"k":[{"z":1,"z":2}]}]`: false,
		`{"a":`:                           false,
	} {
		if err := RejectDuplicateKeys([]byte(input)); (err == nil) != ok {
			t.Errorf("%s: err = %v, want ok = %t", input, err, ok)
		}
	}
}
