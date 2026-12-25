package main

import (
	"math"
	"sync"
	"time"
)

const (
	historyStep = time.Minute
	historySize = 24 * 60 // 24 小时，每分钟一个点，约 50 KB 内存
)

// 走势图的数据，顺序与 point.values 一致。
const (
	seriesCPU = iota
	seriesMemory
	seriesTemperature
	seriesRx
	seriesTx
	seriesCount
)

type point struct {
	at     int64 // Unix 秒
	values [seriesCount]float32
}

// History 只存在内存里，重启后重新开始，不写硬盘。
type History struct {
	mu     sync.Mutex
	points []point
	next   int // 写满后，下一个要覆盖的位置
}

// HistoryView 是给页面画图的数据。每个点是 [时间, CPU, 内存, 温度, 下载, 上传]，
// 读不到的为 null。
type HistoryView struct {
	Now    int64        `json:"now"`
	Range  int64        `json:"range"`
	Step   int64        `json:"step"`
	Points [][]*float64 `json:"points"`
	// 平均和最高按每分钟的数据算，不受合并影响
	Average []*float64 `json:"average"`
	Max     []*float64 `json:"max"`
}

// run 每分钟记一次。CPU 和网速是这一分钟的平均值。
func (h *History) run(m *Monitor) {
	previous, _ := m.sample()
	time.Sleep(2 * time.Second) // 先很快记下第一个点，不用等一分钟
	ticker := time.NewTicker(historyStep)
	for {
		p := point{at: time.Now().Unix()}
		for i := range p.values {
			p.values[i] = float32(math.NaN())
		}
		if now, err := m.sample(); err == nil {
			if !previous.at.IsZero() {
				r := ratesBetween(previous, now)
				p.values[seriesCPU] = float32(r.cpu)
				if r.network != nil {
					p.values[seriesRx] = float32(r.network.RxPerSec)
					p.values[seriesTx] = float32(r.network.TxPerSec)
				}
			}
			previous = now
		}
		if u, err := m.memory(); err == nil {
			p.values[seriesMemory] = float32(u.Percent)
		}
		if t, err := m.temperature(); err == nil {
			p.values[seriesTemperature] = float32(t)
		}
		h.add(p)
		<-ticker.C
	}
}

func (h *History) add(p point) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.points) < historySize {
		h.points = append(h.points, p)
		return
	}
	h.points[h.next] = p
	h.next = (h.next + 1) % historySize
}

// view 取最近一段时间的数据，并把每 step 时间内的点合并成平均值。
func (h *History) view(now time.Time, span, step time.Duration) HistoryView {
	v := HistoryView{
		Now:    now.Unix(),
		Range:  int64(span.Seconds()),
		Step:   int64(step.Seconds()),
		Points: [][]*float64{},
	}
	var all, bucket averages
	bucketID, lastAt := int64(-1), int64(0)
	flush := func() {
		if bucketID >= 0 {
			at := float64(lastAt)
			v.Points = append(v.Points, append([]*float64{&at}, bucket.mean()...))
		}
		bucket = averages{}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.points {
		p := h.points[(h.next+i)%len(h.points)]
		// 没有硬件时钟的树莓派开机后会校时，时间对不上的旧点直接略过
		if p.at <= v.Now-v.Range || p.at > v.Now || p.at < lastAt {
			continue
		}
		if id := p.at / v.Step; id != bucketID {
			flush()
			bucketID = id
		}
		lastAt = p.at
		bucket.add(p)
		all.add(p)
	}
	flush()
	v.Average, v.Max = all.mean(), all.highest()
	return v
}

type averages struct {
	sum, max [seriesCount]float64
	count    [seriesCount]int
}

func (a *averages) add(p point) {
	for i, value := range p.values {
		f := float64(value)
		if math.IsNaN(f) {
			continue
		}
		if a.count[i] == 0 || f > a.max[i] {
			a.max[i] = f
		}
		a.sum[i] += f
		a.count[i]++
	}
}

func (a *averages) mean() []*float64 {
	return a.collect(func(i int) float64 { return a.sum[i] / float64(a.count[i]) })
}

func (a *averages) highest() []*float64 {
	return a.collect(func(i int) float64 { return a.max[i] })
}

func (a *averages) collect(value func(i int) float64) []*float64 {
	out := make([]*float64, seriesCount)
	for i := range out {
		if a.count[i] > 0 {
			v := round1(value(i))
			out[i] = &v
		}
	}
	return out
}
