package main

// Вкладка «Вручную»: заказы с одним товаром (1 SKU, 1 шт.) из списка пользователя переводятся
// на следующий статус все разом одной кнопкой.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// BulkOrder — заказ в списке ручного перевода.
type BulkOrder struct {
	PostingNumber string        `json:"posting_number"`
	Created       time.Time     `json:"created"`
	Stage         int           `json:"stage"` // текущий этап (0…3)
	Status        string        `json:"status"`
	Substatus     string        `json:"substatus,omitempty"`
	WindowBegin   time.Time     `json:"window_begin"`
	WindowEnd     time.Time     `json:"window_end"`
	Products      []BulkProduct `json:"products"`

	posting *Posting
}

type BulkProduct struct {
	SKU      int64  `json:"sku"`
	Name     string `json:"name"`
	Quantity int    `json:"quantity"`
}

// BulkItem — отмеченный заказ: номер и этап, который пользователь видел на экране.
type BulkItem struct {
	PostingNumber string
	From          int
}

type BulkResult struct {
	PostingNumber string `json:"posting_number"`
	OK            bool   `json:"ok"`
	Text          string `json:"text"`
}

// parseSKUs — список SKU из поля ввода: через пробел, запятую, точку с запятой или с новой строки.
func parseSKUs(text string) ([]int64, error) {
	var out []int64
	seen := map[int64]bool{}
	for _, f := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(" \t\r\n,;", r) }) {
		v, err := strconv.ParseInt(f, 10, 64)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("«%s» — не похоже на SKU", f)
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out, nil
}

// bulkMatch — заказ подходит: ровно один товар, 1 шт., SKU из списка.
func bulkMatch(p *Posting, skus map[int64]bool) bool {
	return len(p.Products) == 1 && p.Products[0].Quantity == 1 && skus[p.Products[0].SKU]
}

// knownStages — этапы, до которых программа уже довела заказы. Ozon не всегда сразу (или вообще)
// показывает новый статус — например, после «Курьер в пути», — поэтому учитываем и свои записи.
func (m *Manager) knownStages(p *Profile) map[string]int {
	out := map[string]int{}
	if !p.Live {
		return out // тестовый прогон в Ozon ничего не менял
	}
	m.mu.Lock()
	w := m.workers[p.ID]
	for pn, st := range m.bulkDone[p.ID] {
		out[pn] = st
	}
	m.mu.Unlock()
	if w != nil {
		for _, v := range w.Status().Postings {
			out[v.PostingNumber] = max(out[v.PostingNumber], v.Stage)
		}
		return out
	}
	for _, e := range LoadJournal(filepath.Join(m.dir, "journal", p.ID+"_live.json")).All() {
		out[e.PostingNumber] = max(out[e.PostingNumber], e.Stage)
	}
	return out
}

func (m *Manager) bulkClient(id string) (Profile, *Client, error) {
	p, ok := m.store.Get(id)
	if !ok {
		return p, nil, fmt.Errorf("магазин не найден")
	}
	if !p.Demo && (p.ClientID == "" || p.APIKey == "") {
		return p, nil, fmt.Errorf("не указаны Client-Id и API-ключ (вкладка «Настройки»)")
	}
	if p.WarehouseID == 0 {
		return p, nil, fmt.Errorf("не выбран склад (вкладка «Настройки»)")
	}
	c := NewClient(&p, m.mocks)
	c.readOnly = !p.Live
	return p, c, nil
}

func (m *Manager) bulkList(ctx context.Context, p *Profile, c *Client) ([]*BulkOrder, error) {
	now := time.Now()
	since := now.AddDate(0, 0, -p.LookbackDays)
	to := now.Add(24 * time.Hour)
	out := []*BulkOrder{}
	if len(p.BulkSKUs) == 0 {
		return out, nil
	}
	skus := map[int64]bool{}
	for _, v := range p.BulkSKUs {
		skus[v] = true
	}
	known := m.knownStages(p)
	seen := map[string]bool{}
	for _, st := range listStatuses {
		ps, err := c.ListPostings(ctx, p.WarehouseID, st, since, to)
		if err != nil {
			var oe *OzonError
			// Как в автоматизации: статус, который Ozon не принимает в фильтре, пропускаем.
			if st != "awaiting_packaging" && errors.As(err, &oe) && oe.Status >= 400 && oe.Status < 500 && oe.Status != 429 && oe.Status != 401 && oe.Status != 403 {
				continue
			}
			if len(ps) == 0 {
				return nil, fmt.Errorf("не удалось получить заказы (%s): %w", st, err)
			}
		}
		for i := range ps {
			po := &ps[i]
			stage, ok, final := realStage(po)
			if seen[po.PostingNumber] || !ok || final != "" || !bulkMatch(po, skus) {
				continue
			}
			seen[po.PostingNumber] = true
			if stage = max(stage, known[po.PostingNumber]); stage >= StageDelivered {
				continue
			}
			begin, end := po.Window()
			o := &BulkOrder{PostingNumber: po.PostingNumber, Created: po.InProcessAt.Time, Stage: stage, Status: po.Status,
				Substatus: po.Substatus, WindowBegin: begin, WindowEnd: end, Products: []BulkProduct{}, posting: po}
			for _, pr := range po.Products {
				o.Products = append(o.Products, BulkProduct{SKU: pr.SKU, Name: pr.Name, Quantity: pr.Quantity})
			}
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].WindowEnd.Equal(out[j].WindowEnd) {
			return out[i].WindowEnd.Before(out[j].WindowEnd)
		}
		return out[i].PostingNumber < out[j].PostingNumber
	})
	return out, nil
}

// BulkList — заказы склада с SKU из списка, которые ещё можно перевести дальше.
func (m *Manager) BulkList(ctx context.Context, id string) ([]*BulkOrder, error) {
	p, c, err := m.bulkClient(id)
	if err != nil {
		return nil, err
	}
	return m.bulkList(ctx, &p, c)
}

// BulkMove переводит отмеченные заказы на следующий этап; deliver — сразу в «Условно доставлен»
// (для заказов «Доставляется» и «Курьер в пути»). Заказ, статус которого изменился после того,
// как пользователь его отметил, не трогается — чтобы не перевести на два шага.
func (m *Manager) BulkMove(ctx context.Context, id string, items []BulkItem, deliver bool) ([]BulkResult, error) {
	m.bulkMu.Lock()
	defer m.bulkMu.Unlock()
	p, c, err := m.bulkClient(id)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("не отмечено ни одного заказа")
	}
	list, err := m.bulkList(ctx, &p, c)
	if err != nil {
		return nil, err
	}
	byPN := map[string]*BulkOrder{}
	for _, o := range list {
		byPN[o.PostingNumber] = o
	}
	log := m.Log(id)
	res := []BulkResult{}
	done := func(o *BulkOrder, to int, err error) {
		name := actionNames[to]
		if err != nil {
			res = append(res, BulkResult{o.PostingNumber, false, fmt.Sprintf("«%s»: %v", name, err)})
			log.Add("err", "Вручную: заказ %s: не удалось «%s»: %v", o.PostingNumber, name, err)
			return
		}
		res = append(res, BulkResult{o.PostingNumber, true, "«" + name + "» — выполнено"})
		log.Add("ok", "Вручную: заказ %s: «%s» — выполнено.", o.PostingNumber, name)
		m.mu.Lock()
		if m.bulkDone[id] == nil {
			m.bulkDone[id] = map[string]int{}
		}
		m.bulkDone[id][o.PostingNumber] = to
		m.mu.Unlock()
	}

	groups := map[int][]*BulkOrder{} // целевой этап → заказы
	seen := map[string]bool{}
	for _, it := range items {
		if seen[it.PostingNumber] {
			continue
		}
		seen[it.PostingNumber] = true
		o := byPN[it.PostingNumber]
		switch {
		case o == nil:
			res = append(res, BulkResult{it.PostingNumber, false, "заказа больше нет в списке — статус уже изменился"})
			continue
		case o.Stage != it.From:
			res = append(res, BulkResult{it.PostingNumber, false, "статус уже изменился: сейчас «" + stageNames[o.Stage] + "» — не трогаю"})
			continue
		}
		to := o.Stage + 1
		if deliver {
			if o.Stage < StageDelivering {
				res = append(res, BulkResult{it.PostingNumber, false, "сразу в «Условно доставлен» можно только из «Доставляется» или «Курьер в пути»"})
				continue
			}
			to = StageDelivered
		}
		if !p.Live {
			log.Add("test", "[ТЕСТ] Вручную: заказ %s: «%s» — сделал бы запрос %s. В Ozon ничего не отправлено.", o.PostingNumber, actionNames[to], actionPaths[to])
			res = append(res, BulkResult{o.PostingNumber, true, "[ТЕСТ] «" + actionNames[to] + "» — в Ozon ничего не отправлено"})
			continue
		}
		groups[to] = append(groups[to], o)
	}

	for _, o := range groups[StageShipped] {
		done(o, StageShipped, c.Ship(ctx, o.posting))
	}
	for _, to := range []int{StageDelivering, StageLastMile, StageDelivered} {
		list := groups[to]
		for i := 0; i < len(list); i += batchSize {
			chunk := list[i:min(i+batchSize, len(list))]
			pns := make([]string, len(chunk))
			for k, o := range chunk {
				pns[k] = o.PostingNumber
			}
			r, err := c.SetStatusBatch(ctx, actionPaths[to], pns)
			var oe *OzonError
			if err != nil && len(chunk) > 1 && errors.As(err, &oe) && oe.Status >= 400 && oe.Status < 500 && oe.Status != 429 {
				// Ozon отклонил пачку целиком — по одному, чтобы один заказ не держал остальные.
				for _, o := range chunk {
					done(o, to, c.SetStatus(ctx, actionPaths[to], o.PostingNumber))
				}
				continue
			}
			for _, o := range chunk {
				e := err
				if e == nil {
					e = r[o.PostingNumber]
				}
				done(o, to, e)
			}
		}
	}
	ok := 0
	for _, r := range res {
		if r.OK {
			ok++
		}
	}
	log.Add("info", "Вручную: переведено %d из %d.%s", ok, len(res), map[bool]string{true: "", false: " Ошибки — выше."}[ok == len(res)])
	m.Kick(id) // идущая автоматизация сразу увидит новые статусы
	return res, nil
}

// parseBulkItems — отмеченные заказы из запроса.
func parseBulkItems(v any) []BulkItem {
	list, _ := v.([]any)
	var out []BulkItem
	for _, x := range list {
		m, _ := x.(map[string]any)
		if m == nil {
			continue
		}
		from, ok := num(m, "from")
		if pn := strings.TrimSpace(str(m, "posting_number")); pn != "" && ok {
			out = append(out, BulkItem{PostingNumber: pn, From: int(from)})
		}
	}
	return out
}
