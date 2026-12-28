package main

import (
	"database/sql"
	"errors"
	"log"
	"math"
	"net/url"
	"os"
	"sync"
	"time"

	"modernc.org/sqlite"
)

const (
	sampleEvery = 5 * time.Second    // 固定采集，不管有没有人打开页面
	saveEvery   = time.Minute        // 先放内存，一起写进硬盘，减少 SD 卡的写入次数
	keepFor     = 7 * 24 * time.Hour // 更早的自动删除
	maxPending  = 15 * 60 / 5        // 硬盘写不进去时，最多在内存里留 15 分钟
	maxPoints   = 340                // 一张图最多几个点，多了也看不出来
)

// 走势图的数据，顺序与 point.values 一致。
const (
	seriesCPU = iota
	seriesMemory
	seriesTemperature
	seriesRx
	seriesTx
	seriesGPU
	seriesBattery
	seriesVoltage
	seriesCount
)

// 数据库里存整数比较省空间，百分比和温度保留一位小数，电压两位。
var seriesScale = [seriesCount]float64{10, 10, 10, 1, 1, 10, 10, 100}

type point struct {
	at     int64 // Unix 秒
	values [seriesCount]float64
}

// History 把走势存在 SQLite 里，重启后还在。
type History struct {
	mu      sync.Mutex
	db      *sql.DB
	pending []point // 还没写进硬盘的
	failing bool    // 上次没写成功，避免每分钟写一行日志
}

// HistoryView 是给页面画图的数据。每个点是 [时间, CPU, 内存, 温度, 下载, 上传, 显卡, 电量, 电压]，
// 读不到的为 null。Points 是平均值，Peaks 是同一段时间里的最高值。
type HistoryView struct {
	Now    int64        `json:"now"`
	From   int64        `json:"from"`
	To     int64        `json:"to"`
	Step   int64        `json:"step"`
	Points [][]*float64 `json:"points"`
	Peaks  [][]*float64 `json:"peaks"`
	// 整段时间的平均和最高，不受合并影响
	Average []*float64 `json:"average"`
	Max     []*float64 `json:"max"`
}

// openHistory 打开数据库。打不开时改存在内存里，走势照样能看，只是重启后会消失。
func openHistory(path string) *History {
	db, err := openDatabase(path)
	if isDamaged(err) {
		// 走势坏了可以重新累积，不能因此打不开面板
		log.Printf("history.db is damaged, starting a new one: %v", err)
		os.Remove(path + "-wal")
		os.Remove(path + "-shm")
		if err = os.Rename(path, path+".damaged"); err == nil {
			db, err = openDatabase(path)
		}
	}
	if err != nil {
		log.Printf("cannot save trends, they will be lost after a restart: %v", err)
		if db, err = openDatabase(""); err != nil {
			log.Fatal(err)
		}
	}
	return &History{db: db}
}

var errDamaged = errors.New("integrity check failed")

func isDamaged(err error) bool {
	const corrupt, notDatabase = 11, 26
	var e *sqlite.Error
	return errors.Is(err, errDamaged) || errors.As(err, &e) && (e.Code()&0xff == corrupt || e.Code()&0xff == notDatabase)
}

// openDatabase 的 path 为空时，数据只放在内存里。
func openDatabase(path string) (*sql.DB, error) {
	options := url.Values{"_pragma": {
		"busy_timeout(5000)",
		"journal_mode(WAL)", "synchronous(NORMAL)", // 断电也不会损坏，而且写得最少
		"cache_size(-512)",
		"temp_store(MEMORY)", // 容器里没有可以写的临时目录
	}}
	name := "file::memory:?" + options.Encode()
	if path != "" {
		name = (&url.URL{Scheme: "file", Path: path, RawQuery: options.Encode()}).String()
	}
	db, err := sql.Open("sqlite", name)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // 只放在内存里时，每个连接都是另一个数据库
	var check string
	if err = db.QueryRow("PRAGMA quick_check(1)").Scan(&check); err == nil && check != "ok" {
		err = errDamaged
	}
	if err == nil {
		_, err = db.Exec(`CREATE TABLE IF NOT EXISTS samples (
			at INTEGER PRIMARY KEY, cpu INTEGER, memory INTEGER, temperature INTEGER, rx INTEGER, tx INTEGER, gpu INTEGER, battery INTEGER, voltage INTEGER)`)
	}
	if err == nil {
		err = addColumns(db)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// addColumns 补上旧版数据库没有的栏，原来的走势保留。
func addColumns(db *sql.DB) error {
	for _, column := range []string{"gpu", "battery", "voltage"} {
		var found int
		err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('samples') WHERE name = ?`, column).Scan(&found)
		if err == nil && found == 0 {
			_, err = db.Exec(`ALTER TABLE samples ADD COLUMN ` + column + ` INTEGER`)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// run 每 5 秒采集一次。CPU、显卡和网速是这 5 秒的平均值。
func (h *History) run(m *Monitor) {
	ticker := time.NewTicker(sampleEvery)
	for {
		h.add(m.measure())
		<-ticker.C
	}
}

// measure 采集一次，读不到的为 NaN。
func (m *Monitor) measure() point {
	p := point{}
	for i := range p.values {
		p.values[i] = math.NaN()
	}
	if r, err := m.refresh(); err == nil {
		p.values[seriesCPU] = r.cpu
		if r.gpu != nil {
			p.values[seriesGPU] = *r.gpu
		}
		if r.network != nil {
			p.values[seriesRx], p.values[seriesTx] = r.network.RxPerSec, r.network.TxPerSec
		}
	}
	if u, err := m.memory(); err == nil {
		p.values[seriesMemory] = u.Percent
	}
	if t, err := m.temperature(); err == nil {
		p.values[seriesTemperature] = t
	}
	if m.battery != nil {
		m.battery.sample()
		if b := m.battery.current(); b != nil && b.Voltage != nil {
			p.values[seriesBattery], p.values[seriesVoltage] = *b.Percent, *b.Voltage
		}
	}
	p.at = time.Now().Unix()
	return p
}

func (h *History) add(p point) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pending = append(h.pending, p)
	if len(h.pending)%int(saveEvery/sampleEvery) == 0 {
		h.save()
	}
}

// close 在程序停止前把剩下的写完。
func (h *History) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.save()
	if err := h.db.Close(); err != nil {
		log.Printf("close history: %v", err)
	}
}

func (h *History) save() {
	if len(h.pending) == 0 {
		return
	}
	err := h.write(h.pending)
	if err == nil {
		h.pending, h.failing = h.pending[:0], false
		return
	}
	if !h.failing {
		log.Printf("cannot save trends: %v", err)
	}
	h.failing = true
	if extra := len(h.pending) - maxPending; extra > 0 {
		h.pending = append(h.pending[:0], h.pending[extra:]...)
	}
}

func (h *History) write(points []point) error {
	tx, err := h.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// 没有硬件时钟的树莓派校时后可能回到同一秒，以新的为准
	insert, err := tx.Prepare(`INSERT OR REPLACE INTO samples (at, cpu, memory, temperature, rx, tx, gpu, battery, voltage) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer insert.Close()
	for _, p := range points {
		row := []any{p.at}
		for i, v := range p.values {
			if math.IsNaN(v) {
				row = append(row, nil)
			} else {
				row = append(row, int64(math.Round(v*seriesScale[i])))
			}
		}
		if _, err := insert.Exec(row...); err != nil {
			return err
		}
	}
	oldest := points[len(points)-1].at - int64(keepFor.Seconds())
	if _, err := tx.Exec(`DELETE FROM samples WHERE at <= ?`, oldest); err != nil {
		return err
	}
	return tx.Commit()
}

// chartStep 选出合适的间隔，让一张图的点数刚好够用。
func chartStep(span int64) int64 {
	steps := []int64{5, 10, 15, 30, 60, 120, 300, 600, 1800}
	for _, step := range steps {
		if span/step <= maxPoints {
			return step
		}
	}
	return steps[len(steps)-1]
}

const bucketQuery = `SELECT max(at),
	count(cpu), sum(cpu), max(cpu), count(memory), sum(memory), max(memory),
	count(temperature), sum(temperature), max(temperature), count(rx), sum(rx), max(rx), count(tx), sum(tx), max(tx),
	count(gpu), sum(gpu), max(gpu), count(battery), sum(battery), max(battery), count(voltage), sum(voltage), max(voltage)
	FROM samples WHERE at >= ? AND at < ?`

// view 取 (from, to] 的数据，并把每个间隔内的点合并成平均值和最高值。
func (h *History) view(now, from, to int64) (HistoryView, error) {
	step := chartStep(to - from)
	v := HistoryView{Now: now, From: from, To: to, Step: step, Points: [][]*float64{}, Peaks: [][]*float64{}}

	h.mu.Lock()
	defer h.mu.Unlock()
	query, err := h.db.Prepare(bucketQuery)
	if err != nil {
		return v, err
	}
	defer query.Close()

	var all averages
	// 分段查比 GROUP BY 省内存，不用先把整段排序
	for start := (from + 1) / step * step; start <= to; start += step {
		first, end := max(start, from+1), min(start+step, to+1)
		bucket, at, err := readBucket(query, first, end)
		if err != nil {
			return v, err
		}
		for _, p := range h.pending {
			if p.at >= first && p.at < end {
				bucket.add(p)
				at = max(at, p.at)
			}
		}
		if at == 0 {
			continue
		}
		all.merge(bucket)
		seconds := float64(at)
		v.Points = append(v.Points, append([]*float64{&seconds}, bucket.mean()...))
		v.Peaks = append(v.Peaks, append([]*float64{&seconds}, bucket.highest()...))
	}
	v.Average, v.Max = all.mean(), all.highest()
	return v, nil
}

func readBucket(query *sql.Stmt, from, to int64) (a averages, at int64, err error) {
	var last sql.NullInt64
	var sum, highest [seriesCount]sql.NullInt64
	into := []any{&last}
	for i := range seriesCount {
		into = append(into, &a.count[i], &sum[i], &highest[i])
	}
	if err := query.QueryRow(from, to).Scan(into...); err != nil {
		return a, 0, err
	}
	for i, scale := range seriesScale {
		a.sum[i], a.max[i] = float64(sum[i].Int64)/scale, float64(highest[i].Int64)/scale
	}
	return a, last.Int64, nil
}

type averages struct {
	sum, max [seriesCount]float64
	count    [seriesCount]int
}

func (a *averages) add(p point) {
	var one averages
	for i, v := range p.values {
		if !math.IsNaN(v) {
			one.sum[i], one.max[i], one.count[i] = v, v, 1
		}
	}
	a.merge(one)
}

func (a *averages) merge(b averages) {
	for i := range seriesCount {
		if b.count[i] == 0 {
			continue
		}
		if a.count[i] == 0 || b.max[i] > a.max[i] {
			a.max[i] = b.max[i]
		}
		a.sum[i] += b.sum[i]
		a.count[i] += b.count[i]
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
			scale := max(seriesScale[i], 10)
			v := math.Round(value(i)*scale) / scale
			out[i] = &v
		}
	}
	return out
}
