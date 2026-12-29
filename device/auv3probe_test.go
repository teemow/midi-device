package device

import (
	"encoding/json"
	"strings"
	"testing"
)

// ccByName indexes a device type's CC controls by name -> CC number for terse
// assertions.
func ccByName(d *DeviceType) map[string]int {
	m := map[string]int{}
	for i := range d.Controls {
		c := &d.Controls[i]
		if c.Type == ControlCC && c.CC != nil {
			m[c.Name] = *c.CC
		}
	}
	return m
}

func TestDeviceTypeFromProbeBasics(t *testing.T) {
	dump := ProbeDump{
		Component: ProbeComponent{Type: "aufx", Subtype: "test", Manufacturer: "acme"},
		Name:      "Test FX",
		Parameters: []ProbeParam{
			{Address: 1, Identifier: "drive", DisplayName: "Drive", Writable: true},
			{Address: 2, Identifier: "tone", DisplayName: "Tone", Writable: true},
			{Address: 3, Identifier: "meter", DisplayName: "Meter", Writable: false},
		},
	}
	def, report, err := DeviceTypeFromProbe(dump, ProbeOptions{})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if def.Transport != "auv3midi" {
		t.Fatalf("transport = %q, want auv3midi", def.Transport)
	}
	if len(def.Controls) != 2 {
		t.Fatalf("controls = %d, want 2 (read-only skipped)", len(def.Controls))
	}
	if len(report.SkippedReadOnly) != 1 {
		t.Fatalf("skipped read-only = %d, want 1", len(report.SkippedReadOnly))
	}
	// First writable param takes the first non-reserved CC at/after StartCC=30.
	// CC 30..34 are all reserved (mixer Mute/Volume on n=4,5 + Bank Select 32),
	// so the first free CC is 35.
	cc := ccByName(def)
	if cc["drive"] != 35 {
		t.Fatalf("drive CC = %d, want 35", cc["drive"])
	}
}

func TestDeviceTypeFromProbeReservedCCsSkipped(t *testing.T) {
	// The generator must skip the reserved AUM mixer/transport + MIDI-reserved
	// band. From StartCC=30 the first two free CCs are 35 and 41 (30,33=Mute,
	// 31,34=Volume, 32=Bank Select, 36,37,39,40=mixer, 38=Data Entry LSB).
	dump := ProbeDump{
		Component: ProbeComponent{Subtype: "rsvd"},
		Parameters: []ProbeParam{
			{Address: 1, Identifier: "a", Writable: true},
			{Address: 2, Identifier: "b", Writable: true},
		},
	}
	def, _, err := DeviceTypeFromProbe(dump, ProbeOptions{})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	cc := ccByName(def)
	if cc["a"] != 35 {
		t.Fatalf("a CC = %d, want 35", cc["a"])
	}
	if cc["b"] != 41 {
		t.Fatalf("b CC = %d, want 41", cc["b"])
	}
	// None of the assigned CCs may fall in the reserved set.
	reserved := ConventionReservedCCs()
	for name, n := range cc {
		if reserved[n] {
			t.Fatalf("control %q got reserved CC %d", name, n)
		}
	}
}

func TestDeviceTypeFromProbePresetEnum(t *testing.T) {
	dump := ProbeDump{
		Component: ProbeComponent{Subtype: "syn"},
		FactoryPresets: []ProbePreset{
			{Number: 0, Name: "Init"},
			{Number: 1, Name: "Lead"},
			{Number: -1, Name: "User Patch"}, // negative: not recallable by PC
		},
	}
	def, report, err := DeviceTypeFromProbe(dump, ProbeOptions{})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if report.PresetControl != "preset" || report.Presets != 2 || report.BankSelect {
		t.Fatalf("preset report = %+v, want name=preset count=2 bank=false", report)
	}
	pc, ok := def.Control("preset")
	if !ok {
		t.Fatal("missing preset control")
	}
	if pc.Type != ControlProgramChange {
		t.Fatalf("preset type = %q, want program_change", pc.Type)
	}
	if pc.Bank {
		t.Fatal("preset must not be banked for 2 presets")
	}
	if pc.Value.Type != ValueEnum {
		t.Fatalf("preset value type = %q, want enum", pc.Value.Type)
	}
	if pc.Value.Values["Lead"] != 1 {
		t.Fatalf("enum Lead = %d, want 1", pc.Value.Values["Lead"])
	}
	// The preset control is first (preset-first).
	if def.Controls[0].Name != "preset" {
		t.Fatalf("first control = %q, want preset", def.Controls[0].Name)
	}
}

func TestDeviceTypeFromProbePresetBankSelect(t *testing.T) {
	// 200 factory presets => recall needs Bank Select; >PresetEnumMax(default
	// 128) => range, not enum.
	var presets []ProbePreset
	for i := 0; i < 200; i++ {
		presets = append(presets, ProbePreset{Number: i, Name: ""})
	}
	dump := ProbeDump{Component: ProbeComponent{Subtype: "big"}, FactoryPresets: presets}
	def, report, err := DeviceTypeFromProbe(dump, ProbeOptions{})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if !report.BankSelect {
		t.Fatal("expected BankSelect for 200 presets")
	}
	pc, _ := def.Control("preset")
	if !pc.Bank {
		t.Fatal("preset control must be banked")
	}
	if pc.Value.Type != ValueRange || pc.Value.Max == nil || *pc.Value.Max != 199 {
		t.Fatalf("preset value = %+v, want range max=199", pc.Value)
	}
}

func TestDeviceTypeFromProbeCurationBudgetAndGroups(t *testing.T) {
	// A small budget forces curation: with explicit selection + group
	// representatives prioritized, every group is covered before the budget runs
	// out and the rest overflow.
	dump := ProbeDump{
		Component: ProbeComponent{Subtype: "grp"},
		Parameters: []ProbeParam{
			{Address: 1, Identifier: "a1", Group: "A", Writable: true},
			{Address: 2, Identifier: "a2", Group: "A", Writable: true},
			{Address: 3, Identifier: "b1", Group: "B", Writable: true},
			{Address: 4, Identifier: "explicit", Group: "C", Writable: true},
		},
	}
	// Budget of 3 CCs (StartCC..MaxCC with the band already excluded). Use a
	// narrow, reservation-free window: CC 70..72 are not in the reserved set.
	def, report, err := DeviceTypeFromProbe(dump, ProbeOptions{
		StartCC: 70, MaxCC: 72, Select: []string{"explicit"},
	})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	cc := ccByName(def)
	// tier1 explicit first, then one representative per remaining group (A, B).
	if _, ok := cc["explicit"]; !ok {
		t.Fatalf("explicit param must be mapped, got %v", cc)
	}
	if _, ok := cc["a1"]; !ok {
		t.Fatalf("group A representative (a1) must be mapped, got %v", cc)
	}
	if _, ok := cc["b1"]; !ok {
		t.Fatalf("group B representative (b1) must be mapped, got %v", cc)
	}
	// a2 (second member of group A) overflows the 3-CC budget.
	if len(report.Overflow) != 1 || report.Overflow[0].Identifier != "a2" {
		t.Fatalf("overflow = %+v, want [a2]", report.Overflow)
	}
}

func TestDeviceTypeFromProbeMacroCollapse(t *testing.T) {
	dump := ProbeDump{
		Component: ProbeComponent{Subtype: "mac"},
		Parameters: []ProbeParam{
			{Address: 10, Identifier: "macro", Writable: true, DependentParameters: []uint64{11, 12}},
			{Address: 11, Identifier: "derived1", Writable: true},
			{Address: 12, Identifier: "derived2", Writable: true},
		},
	}
	def, report, err := DeviceTypeFromProbe(dump, ProbeOptions{})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if len(def.Controls) != 1 || def.Controls[0].Name != "macro" {
		t.Fatalf("controls = %+v, want only the macro", def.Controls)
	}
	if len(report.DerivedSkipped) != 2 {
		t.Fatalf("derived skipped = %d, want 2", len(report.DerivedSkipped))
	}
	if len(report.MacroControls) != 1 || report.MacroControls[0] != "macro" {
		t.Fatalf("macro controls = %v, want [macro]", report.MacroControls)
	}
}

// probeIDVectors pins ProbeID for a handful of components. The stagebox app
// mirrors ProbeID in AudioUnitDetails.fileID and tests the same vectors, so a
// change here must land there too.
var probeIDVectors = []struct {
	component ProbeComponent
	name      string
	want      string
}{
	{ProbeComponent{Type: "aufx", Subtype: "dely", Manufacturer: "acme"}, "Delay", "aufx-dely-acme"},
	{ProbeComponent{Type: "aumu", Subtype: "Ab12", Manufacturer: "XyZw"}, "Synth", "aumu-_ab12-_xy_zw"},
	{ProbeComponent{Type: "aumi", Subtype: "Ab12", Manufacturer: "XyZw"}, "Synth MIDI", "aumi-_ab12-_xy_zw"},
	{ProbeComponent{Type: "aumu", Subtype: "AB12", Manufacturer: "XyZw"}, "Synth (old)", "aumu-_a_b12-_xy_zw"},
	{ProbeComponent{Type: "aumi", Subtype: "a b_", Manufacturer: "Mn-1"}, "Odd", "aumi-a__20b__5f-_mn__2d1"},
	{ProbeComponent{Type: "aumf", Subtype: "", Manufacturer: "acme"}, "No Subtype", "aumf--acme"},
	// No component type: the earlier subtype/name id.
	{ProbeComponent{Subtype: "Dist"}, "Distortion", "dist"},
	{ProbeComponent{}, "My Plugin", "my_plugin"},
	{ProbeComponent{}, "", ""},
}

func TestProbeIDVectors(t *testing.T) {
	for _, v := range probeIDVectors {
		if got := ProbeID(ProbeDump{Component: v.component, Name: v.name}); got != v.want {
			t.Errorf("ProbeID(%+v, %q) = %q, want %q", v.component, v.name, got, v.want)
		}
	}
}

// TestProbeIDSharedSubtype covers units that share a subtype: they must get
// different ids, even where letter case is ignored, so neither staged dump
// overwrites the other.
func TestProbeIDSharedSubtype(t *testing.T) {
	cases := map[string][2]ProbeComponent{
		"type differs": {
			{Type: "aumu", Subtype: "Ab12", Manufacturer: "XyZw"},
			{Type: "aumi", Subtype: "Ab12", Manufacturer: "XyZw"},
		},
		"manufacturer differs": {
			{Type: "aufx", Subtype: "dely", Manufacturer: "acme"},
			{Type: "aufx", Subtype: "dely", Manufacturer: "Acme"},
		},
		"subtype case differs": {
			{Type: "aumu", Subtype: "Ab12", Manufacturer: "XyZw"},
			{Type: "aumu", Subtype: "AB12", Manufacturer: "XyZw"},
		},
	}
	for name, pair := range cases {
		a := ProbeID(ProbeDump{Component: pair[0], Name: "Same Name"})
		b := ProbeID(ProbeDump{Component: pair[1], Name: "Same Name"})
		if strings.EqualFold(a, b) {
			t.Errorf("%s: ids %q and %q collide", name, a, b)
		}
	}
}

// TestComponentIDInjective encodes every component built from a small
// alphabet (letters of both cases, a digit, and the bytes the encoding itself
// uses) and checks that no two distinct components share an id, compared
// without case, and that every id is a valid device-type id shape.
func TestComponentIDInjective(t *testing.T) {
	alphabet := []string{"a", "A", "f", "F", "2", "_", "-", " "}
	var codes []string
	codes = append(codes, "")
	for _, x := range alphabet {
		codes = append(codes, x)
		for _, y := range alphabet {
			codes = append(codes, x+y)
		}
	}
	seen := make(map[string]ProbeComponent, len(codes)*len(codes)*4)
	for _, typ := range []string{"aumu", "aumi"} {
		for _, sub := range codes {
			for _, mfr := range codes {
				c := ProbeComponent{Type: typ, Subtype: sub, Manufacturer: mfr}
				id := ComponentID(c)
				if !idPattern.MatchString(id) {
					t.Fatalf("ComponentID(%+v) = %q, not a valid device-type id", c, id)
				}
				key := strings.ToLower(id)
				if prev, ok := seen[key]; ok {
					t.Fatalf("ComponentID(%+v) = ComponentID(%+v) = %q", c, prev, id)
				}
				seen[key] = c
			}
		}
	}
}

func TestDeviceTypeFromProbeUsesComponentID(t *testing.T) {
	dump := ProbeDump{
		Component:  ProbeComponent{Type: "aumu", Subtype: "Ab12", Manufacturer: "XyZw"},
		Name:       "Synth",
		Parameters: []ProbeParam{{Address: 1, Identifier: "cutoff", Writable: true}},
	}
	def, _, err := DeviceTypeFromProbe(dump, ProbeOptions{})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if def.ID != "aumu-_ab12-_xy_zw" {
		t.Fatalf("device-type id = %q, want aumu-_ab12-_xy_zw", def.ID)
	}
}

// A receiver decodes a dump and stores it encoded again, so a field that
// ProbeParam lacks is lost there.
func TestProbeDumpKeepsWords(t *testing.T) {
	const words = `"valueWords":["-inf dB","−3.07 dB"],"wordGaps":[0,1],` +
		`"otherWords":[{"address":18446744073709551615,"value":0,"words":["10 ms"],"wordGaps":[2]},{"address":3,"value":1}]`
	var dump ProbeDump
	if err := json.Unmarshal([]byte(`{"parameters":[{"address":1,`+words+`},{"address":2}]}`), &dump); err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(dump)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stored), words) {
		t.Fatalf("stored %s, want %s", stored, words)
	}
	for _, key := range []string{"valueWords", "otherWords"} {
		if n := strings.Count(string(stored), key); n != 1 {
			t.Fatalf("stored %s, want %s once", stored, key)
		}
	}
}
