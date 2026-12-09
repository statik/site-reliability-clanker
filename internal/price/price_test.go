package price_test

import (
	"testing"

	"github.com/statik/site-reliability-clanker/internal/price"
)

func TestTheListHasThePriceOfAKnownSize(t *testing.T) {
	cases := map[string]float64{"t4g.medium": 0.0336, "db.t4g.micro": 0.016,
		"db.t4g.small": 0.032, price.EKSCluster: 0.10,
		price.RDSStorageGiB: 0.115 / price.HoursEachMonth, "db.t4g.small" + price.MultiAZ: 0.065,
		price.RDSStorageMultiAZGiB: 0.23 / price.HoursEachMonth,
		price.RDSSnapshotGiB:       0.095 / price.HoursEachMonth}
	for size, want := range cases {
		got, ok := price.AWS.Hourly(size)
		if !ok || got != want {
			t.Errorf("%s: %v, %v; want %v", size, got, ok, want)
		}
	}
}

func TestTheListHasNoPriceForAnUnknownSize(t *testing.T) {
	for _, size := range []string{"m7g.48xlarge", "db.r7g.16xlarge", ""} {
		if got, ok := price.AWS.Hourly(size); ok {
			t.Errorf("%q has the price %v, want none", size, got)
		}
	}
}
