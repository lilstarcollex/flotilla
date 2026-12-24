// Summarize the raw lab output without depending on external statistics packages.
package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type result struct {
	BPS     float64 `json:"bits_per_second"`
	Bytes   int64   `json:"bytes"`
	Seconds float64 `json:"seconds"`
	Lost    float64 `json:"lost_percent"`
	Jitter  float64 `json:"jitter_ms"`
	Retrans int     `json:"retransmits"`
}
type iperf struct {
	Error string `json:"error"`
	End   struct {
		Sent result `json:"sum_sent"`
		Recv result `json:"sum_received"`
	} `json:"end"`
}

var times = regexp.MustCompile(`time[=<]([0-9.]+) ms`)
var transmitted = regexp.MustCompile(`([0-9]+) packets transmitted`)

func check(err error) {
	if err != nil {
		panic(err)
	}
}
func read(path string) []byte { b, e := os.ReadFile(path); check(e); return b }
func number(s string) float64 { v, e := strconv.ParseFloat(s, 64); check(e); return v }
func str(v float64) string    { return strconv.FormatFloat(v, 'f', 4, 64) }
func percentile(v []float64, p float64) float64 {
	slices.Sort(v)
	return v[int(math.Ceil(float64(len(v))*p))-1]
}
func csvFile(path string, rows [][]string) {
	f, e := os.Create(path)
	check(e)
	w := csv.NewWriter(f)
	check(w.WriteAll(rows))
	check(f.Close())
}

func main() {
	if len(os.Args) != 2 {
		panic("usage: report DIR")
	}
	dir := os.Args[1]
	files, e := filepath.Glob(filepath.Join(dir, "*-*-*-*.json"))
	check(e)
	if len(files) == 0 {
		panic("no measurements")
	}
	header := strings.Fields("profile variant stream round mbps rtt50_ms rtt95_ms ping_loss_pct cgroup_cores client_cores server_cores client_rss_mib server_rss_mib client_peak_mib server_peak_mib udp_loss_pct udp_jitter_ms tcp_retrans wire_tx_per_delivered_byte")
	rows := [][]string{header}
	groups := map[string][][]float64{}
	for _, f := range files {
		parts := strings.Split(strings.TrimSuffix(filepath.Base(f), ".json"), "-")
		key := strings.Join([]string{parts[0], parts[1], parts[3]}, " ")
		var x iperf
		check(json.Unmarshal(read(f), &x))
		if x.Error != "" || x.End.Recv.Seconds <= 0 || x.End.Recv.Bytes <= 0 {
			panic(f + ": " + x.Error)
		}
		v := strings.Fields(string(read(strings.TrimSuffix(f, ".json") + ".stat")))
		if len(v) != 20 {
			panic("incomplete sample " + f)
		}
		var stats [20]float64
		for i, s := range v {
			stats[i] = number(s)
		}
		delta := func(i int) float64 { return stats[i+10] - stats[i] }
		seconds := delta(0)
		if seconds <= 0 {
			panic("invalid sample interval")
		}
		ping := read(filepath.Join(dir, strings.Join(parts[:3], "-")+".ping"))
		var rtt []float64
		for _, m := range times.FindAllSubmatch(ping, -1) {
			rtt = append(rtt, number(string(m[1])))
		}
		sent := number(string(transmitted.FindSubmatch(ping)[1]))
		row := []float64{x.End.Recv.BPS / 1e6, percentile(rtt, .5), percentile(rtt, .95), 100 * (1 - float64(len(rtt))/sent),
			delta(1) / 1e6 / seconds, delta(2) / 100 / seconds, delta(5) / 100 / seconds,
			stats[13] / 1024, stats[16] / 1024, stats[14] / 1024, stats[17] / 1024,
			x.End.Recv.Lost, x.End.Recv.Jitter, float64(x.End.Sent.Retrans), (delta(8) + delta(9)) / float64(x.End.Recv.Bytes)}
		cols := append(strings.Fields(key), parts[2])
		for _, n := range row {
			cols = append(cols, str(n))
		}
		rows = append(rows, cols)
		groups[key] = append(groups[key], row)
	}
	csvFile(filepath.Join(dir, "samples.csv"), rows)
	header[3] = "runs"
	summary := [][]string{append(header, "min_mbps", "max_mbps")}
	var keys []string
	for k := range groups {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, key := range keys {
		data := groups[key]
		cols := append(strings.Fields(key), strconv.Itoa(len(data)))
		var lo, hi float64
		for i := range data[0] {
			var v []float64
			for _, row := range data {
				v = append(v, row[i])
			}
			slices.Sort(v)
			cols = append(cols, str((v[len(v)/2]+v[(len(v)-1)/2])/2))
			if i == 0 {
				lo, hi = v[0], v[len(v)-1]
			}
		}
		summary = append(summary, append(cols, str(lo), str(hi)))
	}
	csvFile(filepath.Join(dir, "medians.csv"), summary)
	fmt.Printf("%d measurements in %d groups\n", len(files), len(groups))
}
