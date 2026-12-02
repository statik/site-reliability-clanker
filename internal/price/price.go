// Package price holds the on-demand list prices of AWS that S.R.C. estimates with. The
// installer prices the home stack with them, and the core prices the layers that it plans
// at apply time. Each price was read from AWS on a known date. A size without a price
// stays without one: no price is better than a wrong one.
package price

// HoursEachWeek turns a price for each hour into a price for one week.
const HoursEachWeek = 168

// The sizes of the list that are not an EC2 instance type or an RDS instance class.
const (
	// EKSCluster is the control plane of one EKS cluster with standard support.
	EKSCluster = "EKS cluster, standard support"
	// ApplicationLoadBalancer is one Application Load Balancer, without its capacity units.
	ApplicationLoadBalancer = "Application Load Balancer"
	// FargateKeycloak is the Fargate task of Keycloak: ARM64, 1 vCPU and 2 GiB.
	FargateKeycloak = "Fargate ARM64, 1 vCPU, 2 GiB"
	// KMSKey is one KMS customer key.
	KMSKey = "KMS customer key, 1 USD a month"
	// RDSStorageGiB is one GiB of gp3 storage of RDS for PostgreSQL in one availability
	// zone, without extra IOPS or throughput.
	RDSStorageGiB = "RDS gp3 storage, 1 GiB"
	// RDSStorageMultiAZGiB is one GiB of gp3 storage of RDS for PostgreSQL with a standby
	// in a second zone (Multi-AZ).
	RDSStorageMultiAZGiB = "RDS gp3 storage, Multi-AZ, 1 GiB"
	// RDSSnapshotGiB is one GiB of the storage of snapshots of RDS beyond the free backup
	// storage, which a snapshot of a deleted database always is.
	RDSSnapshotGiB = "RDS snapshot storage, 1 GiB"
)

// MultiAZ is the suffix of the size of an RDS instance class with a standby in a second
// zone, such as "db.t4g.small" + MultiAZ.
const MultiAZ = " Multi-AZ"

// HoursEachMonth is the number of hours of a month in the prices of AWS for each month.
const HoursEachMonth = 730

// List holds the on-demand list prices of one AWS region, in USD for each hour, by the
// size that AWS bills.
type List struct {
	// Region names the region as the AWS price pages name it.
	Region string
	// Checked is the date on which most prices were read.
	Checked string
	hourly  map[string]float64
}

// Hourly returns the price of one size for each hour, and false when the list has no price
// for the size.
func (l List) Hourly(size string) (float64, bool) {
	hourly, ok := l.hourly[size]
	return hourly, ok
}

// AWS holds the prices of US West (Oregon). An EC2 size is an instance type with Linux. An
// RDS size is an instance class of PostgreSQL in one availability zone, or with MultiAZ in
// two, without storage.
//
// A person read most prices from the AWS price pages on the date in Checked. The prices of
// the load balancer, of Keycloak and of the key were read on 2026-11-25 from the examples
// of their price pages, which use the prices of US East (N. Virginia); the pages did not
// show the prices of Oregon. The prices of the EKS cluster and of t4g.medium were read on
// 2026-11-30 from the AWS price list of US West (Oregon), and those of db.t4g.small, of the
// classes with Multi-AZ, of the storage of RDS and of its snapshots on 2026-12-02 from the
// same list. A price for each month is a price for each hour of HoursEachMonth hours.
var AWS = List{Region: "US West (Oregon)", Checked: "2026-11-18", hourly: map[string]float64{
	"t4g.small":              0.0168,
	"t4g.medium":             0.0336,
	"db.t4g.micro":           0.016,
	"db.t4g.small":           0.032,
	"db.t4g.micro" + MultiAZ: 0.032,
	"db.t4g.small" + MultiAZ: 0.065,
	EKSCluster:               0.10,
	ApplicationLoadBalancer:  0.0225,
	FargateKeycloak:          0.03238 + 2*0.00356,
	KMSKey:                   1.0 / HoursEachMonth,
	RDSStorageGiB:            0.115 / HoursEachMonth,
	RDSStorageMultiAZGiB:     0.23 / HoursEachMonth,
	RDSSnapshotGiB:           0.095 / HoursEachMonth,
}}
