package gen_test

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/snclabs/plant-flow/internal/engine"
	"github.com/snclabs/plant-flow/internal/gen"
	"github.com/snclabs/plant-flow/internal/model"
)

// The file testdata/java_digests.txt was printed by the Java version of the generator
// (TopologyGenerator): one line per network with the SHA-256 of its operations, of its lists
// of equipment and zones, and of the demand events of one seed. The tests below compute the
// same digests from the networks of this package, so a network or a demand that differs from
// Java's in a single id, zone, conductance or position fails here.
//
// The text that is hashed, in UTF-8:
//
//   - operations: one line per operation, the fields op, id, kind, zone, head, from, to,
//     directed, open and conductance separated by tabs; a text that is not given is empty, a
//     number is the 16 hexadecimal digits of its IEEE 754 bits and "-" when not given, a flag
//     is "true", "false" or "-";
//   - lists: the line "equipment", one line per id, the line "zones", one line per zone, the
//     line "supply" and the id of the supply;
//   - events: one line per event, the fields event id, asset id, field, event time, value (as a
//     number above), unit and quality separated by tabs.

func bits(v *float64) string {
	if v == nil {
		return "-"
	}
	return hexPad(math.Float64bits(*v))
}

func hexPad(v uint64) string {
	s := strconv.FormatUint(v, 16)
	return strings.Repeat("0", 16-len(s)) + s
}

func flag(v *bool) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatBool(*v)
}

func sha(text *strings.Builder) string {
	sum := sha256.Sum256([]byte(text.String()))
	return hex.EncodeToString(sum[:])
}

func opsDigest(ops []model.Op) string {
	var sb strings.Builder
	for _, o := range ops {
		sb.WriteString(strings.Join([]string{o.Op, o.ID, o.Kind, o.Zone, bits(o.Head), o.From, o.To, flag(o.Directed), flag(o.Open), bits(o.Conductance)}, "\t"))
		sb.WriteByte('\n')
	}
	return sha(&sb)
}

func listsDigest(net *gen.Network) string {
	var sb strings.Builder
	sb.WriteString("equipment\n")
	for _, id := range net.Equipment {
		sb.WriteString(id + "\n")
	}
	sb.WriteString("zones\n")
	for _, zone := range net.Zones {
		sb.WriteString(zone + "\n")
	}
	sb.WriteString("supply\n" + net.Supply + "\n")
	return sha(&sb)
}

func eventsDigest(events []engine.SensorEvent) string {
	var sb strings.Builder
	for _, e := range events {
		quality := ""
		if e.Quality != nil {
			quality = *e.Quality
		}
		sb.WriteString(strings.Join([]string{e.EventID, e.AssetID, e.Field, strconv.FormatInt(e.EventTimeMillis, 10), bits(e.Value), e.Unit, quality}, "\t"))
		sb.WriteByte('\n')
	}
	return sha(&sb)
}

func TestNetworksAndDemandAreTheOnesOfTheJavaVersion(t *testing.T) {
	f, err := os.Open("testdata/java_digests.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	num := func(s string) int64 {
		t.Helper()
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatalf("bad number %q in the reference file", s)
		}
		return v
	}
	cases := 0
	shapes := map[string]int{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Fields(line)
		if len(c) != 14 {
			t.Fatalf("bad line in the reference file: %q", line)
		}
		zoning, err := gen.ParseZoning(c[5])
		if err != nil {
			t.Fatalf("bad zoning in the reference file: %q", line)
		}
		name := strings.Join(c[:6], " ")
		net := network(t, c[0], int(num(c[1])), int(num(c[2])), int(num(c[3])), num(c[4]), zoning)
		if int64(len(net.Ops)) != num(c[6]) || int64(len(net.Equipment)) != num(c[7]) || int64(len(net.Zones)) != num(c[8]) {
			t.Errorf("%s: %d operations, %d pieces of equipment, %d zones; Java has %s, %s, %s", name, len(net.Ops), len(net.Equipment), len(net.Zones), c[6], c[7], c[8])
		}
		if got := opsDigest(net.Ops); got != c[9] {
			t.Errorf("%s: the operations differ from Java's (digest %s, want %s)", name, got, c[9])
		}
		if got := listsDigest(net); got != c[10] {
			t.Errorf("%s: equipment, zones or supply differ from Java's (digest %s, want %s)", name, got, c[10])
		}
		if got := eventsDigest(gen.Demand(net, num(c[12]), num(c[11]), "e")); got != c[13] {
			t.Errorf("%s: the demand of seed %s differs from Java's (digest %s, want %s)", name, c[11], got, c[13])
		}
		cases++
		shapes[c[0]+" "+c[5]]++
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if cases < 100 || len(shapes) != 6 {
		t.Errorf("the reference file has %d cases of %d kinds; it is incomplete", cases, len(shapes))
	}
}

// The digests would not notice a mistake made in the same way on both sides, so one small case
// is spelled out as Java prints it: Collections.shuffle of ten assets with seed 42, and the
// first values of new Random(42).nextInt(100_000).
func TestTheShuffleAndTheDemandValuesOfOneSeed(t *testing.T) {
	net := network(t, "mesh", 3, 3, 1, 42, gen.Aligned)
	got := make([]string, 0, 10)
	for _, op := range net.Ops[:10] {
		got = append(got, op.ID)
	}
	if want := strings.Fields(javaShuffle42); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("assets in the order %v, Java has %v", got, want)
	}
	events := gen.Demand(net, 5, 42, "x")
	if len(events) != 9 {
		t.Fatalf("%d events", len(events))
	}
	for i, want := range javaDemand42 {
		e := events[i]
		if e.Value == nil || *e.Value != want {
			t.Errorf("event %d: value %v, Java has %v", i, e.Value, want)
		}
		if e.EventID != "x"+strconv.Itoa(i) || e.AssetID != net.Equipment[i] || e.Field != "demand" || e.EventTimeMillis != 5 || e.Unit != "L/min" || e.Quality == nil || *e.Quality != "good" {
			t.Errorf("event %d: %+v", i, e)
		}
	}
}

// javaShuffle42 holds the ids of the assets of TopologyGenerator.mesh(3, 3, 1, 42) in the order
// of its operations.
const javaShuffle42 = "EQ0_1 EQ2_1 EQ1_0 EQ0_0 EQ0_2 EQ2_2 EQ1_2 EQ1_1 EQ2_0 S0"

// javaDemand42 holds the values of TopologyGenerator.demand(net, 5, 42, "x") for that mesh, by
// their bits: 32.129999999999995 (which is not 32.13), 93.763, 12.248, 49.884, 70.97, 88.525,
// 22.505, 97.918 and 56.519.
var javaDemand42 = []float64{
	math.Float64frombits(0x404010a3d70a3d70),
	math.Float64frombits(0x405770d4fdf3b646),
	math.Float64frombits(0x40287ef9db22d0e5),
	math.Float64frombits(0x4048f126e978d4fe),
	math.Float64frombits(0x4051be147ae147ae),
	math.Float64frombits(0x405621999999999a),
	math.Float64frombits(0x40368147ae147ae1),
	math.Float64frombits(0x40587ac083126e98),
	math.Float64frombits(0x404c426e978d4fdf),
}
