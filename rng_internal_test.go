package dokime

import "testing"

func TestSeedMessage_NamesSourceOfSeed(t *testing.T) {
	tests := []struct {
		name    string
		pkg     string
		base    uint64
		fromEnv bool
		want    string
	}{
		{
			name: "without DOKIME_SEED", pkg: "example.com/app",
			want: `dokime: RNG seed was 42 (from test name "TestX/sub" in example.com/app). ` +
				"A new run of the test gets the same seed.",
		},
		{
			name: "with DOKIME_SEED", pkg: "example.com/app", base: 7, fromEnv: true,
			want: `dokime: RNG seed was 42 (from DOKIME_SEED=7 and test name "TestX/sub" in example.com/app). ` +
				"To get it again, run with DOKIME_SEED=7.",
		},
		{
			name: "without package",
			want: `dokime: RNG seed was 42 (from test name "TestX/sub"). A new run of the test gets the same seed.`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := seedMessage("RNG", 42, "TestX/sub", tt.pkg, tt.base, tt.fromEnv); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestMixSeed_DependsOnEveryInput(t *testing.T) {
	const pkg, name = "example.com/app", "TestX"
	seed := mixSeed(7, pkg, name)
	if mixSeed(7, pkg, name) != seed {
		t.Error("the same inputs must give the same seed")
	}
	others := map[string]uint64{
		"other DOKIME_SEED": mixSeed(8, pkg, name),
		"other package":     mixSeed(7, "example.com/other", name),
		"other test":        mixSeed(7, pkg, "TestY"),
		"shifted boundary":  mixSeed(7, pkg+"T", "estX"),
	}
	for what, other := range others {
		if other == seed {
			t.Errorf("%s gives the same seed", what)
		}
	}
}

func TestTestPackage_IsImportPath(t *testing.T) {
	if got := testPackage(); got != "github.com/sollniss/dokime" {
		t.Errorf("testPackage() = %q, want the import path of this package", got)
	}
}
