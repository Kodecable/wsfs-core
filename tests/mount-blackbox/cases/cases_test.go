package cases

import "testing"

func TestLookupExcludesAdvancedCasesByDefault(t *testing.T) {
	selected, err := Lookup(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range selected {
		if c.RequiresAdvanced() {
			t.Fatalf("default lookup includes advanced case %q", c.Name())
		}
	}
}

func TestLookupRequiresAdvancedFlag(t *testing.T) {
	var advancedName string
	for _, info := range List() {
		if info.Advanced {
			advancedName = info.Name
			break
		}
	}
	if advancedName == "" {
		t.Skip("no advanced cases on this platform")
	}
	if _, err := Lookup([]string{advancedName}, false); err == nil {
		t.Fatalf("Lookup accepted advanced case %q without flag", advancedName)
	}
	selected, err := Lookup([]string{advancedName}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 1 || !selected[0].RequiresAdvanced() {
		t.Fatalf("unexpected selected cases: %#v", selected)
	}
}
