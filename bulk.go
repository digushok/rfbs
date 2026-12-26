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

// bulkFetch — заказы склада (0 — всех складов) в указанных статусах.
func bulkFetch(ctx context.Context, c *Client, warehouseID int64, statuses []string, since, to time.Time) ([]*Posting, error) {
	seen := map[string]bool{}
	var out []*Posting
	for _, st := range statuses {
		ps, err := c.ListPostings(ctx, warehouseID, st, since, to)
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
			if !seen[ps[i].PostingNumber] {
				seen[ps[i].PostingNumber] = true
				out = append(out, &ps[i])
			}
		}
	}
	return out, nil
}

// Статусы для ручного перевода: рабочие и «отправлен продавцом» (это тоже «Доставляется»).
var bulkStatuses = append(append([]string{}, listStatuses...), "sent_by_seller")

// Статусы, из которых перевести нельзя, — только чтобы объяснить, почему заказа нет в списке.
var bulkWaitStatuses = []string{"awaiting_registration", "acceptance_in_progress", "awaiting_approve", "arbitration", "client_arbitration"}

var bulkWaitNames = map[string]string{"awaiting_registration": "ожидает регистрации", "acceptance_in_progress": "идёт приёмка",
	"awaiting_approve": "ожидает подтверждения", "arbitration": "арбитраж", "client_arbitration": "арбитраж"}

func hasSKU(p *Posting, skus map[int64]bool) bool {
	for _, pr := range p.Products {
		if skus[pr.SKU] {
			return true
		}
	}
	return false
}

// bulkList — заказы для перевода и пояснения, что из найденного на складе не подошло и почему.
func (m *Manager) bulkList(ctx context.Context, p *Profile, c *Client) ([]*BulkOrder, []string, error) {
	now := time.Now()
	since := now.AddDate(0, 0, -p.LookbackDays)
	to := now.Add(24 * time.Hour)
	out := []*BulkOrder{}
	notes := []string{}
	if len(p.BulkSKUs) == 0 {
		return out, notes, nil
	}
	skus := map[int64]bool{}
	for _, v := range p.BulkSKUs {
		skus[v] = true
	}
	known := m.knownStages(p)
	all, err := bulkFetch(ctx, c, p.WarehouseID, bulkStatuses, since, to)
	if err != nil {
		return nil, nil, err
	}
	otherSKU, mixed, done := 0, 0, 0
	for _, po := range all {
		stage, ok, final := realStage(po)
		switch {
		case !ok || final != "" || max(stage, known[po.PostingNumber]) >= StageDelivered:
			if hasSKU(po, skus) {
				done++
			}
			continue
		case !hasSKU(po, skus):
			otherSKU++
			continue
		case !bulkMatch(po, skus):
			mixed++
			continue
		}
		stage = max(stage, known[po.PostingNumber])
		begin, end := po.Window()
		o := &BulkOrder{PostingNumber: po.PostingNumber, Created: po.InProcessAt.Time, Stage: stage, Status: po.Status,
			Substatus: po.Substatus, WindowBegin: begin, WindowEnd: end, Products: []BulkProduct{}, posting: po}
		for _, pr := range po.Products {
			o.Products = append(o.Products, BulkProduct{SKU: pr.SKU, Name: pr.Name, Quantity: pr.Quantity})
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].WindowEnd.Equal(out[j].WindowEnd) {
			return out[i].WindowEnd.Before(out[j].WindowEnd)
		}
		return out[i].PostingNumber < out[j].PostingNumber
	})
	if mixed > 0 {
		notes = append(notes, fmt.Sprintf("С SKU из списка, но в заказе больше одного товара или больше 1 шт.: %d — такие не беру.", mixed))
	}
	if done > 0 {
		notes = append(notes, fmt.Sprintf("С SKU из списка, но уже условно доставлены: %d.", done))
	}
	if otherSKU > 0 {
		notes = append(notes, fmt.Sprintf("Недоставленных заказов с другими SKU: %d.", otherSKU))
	}
	return out, notes, nil
}

// bulkWhyEmpty — ничего не нашлось: ищем заказы с этими SKU там, где обычный поиск не смотрит.
func (m *Manager) bulkWhyEmpty(ctx context.Context, p *Profile, c *Client) []string {
	now := time.Now()
	since := now.AddDate(0, 0, -p.LookbackDays)
	to := now.Add(24 * time.Hour)
	skus := map[int64]bool{}
	for _, v := range p.BulkSKUs {
		skus[v] = true
	}
	notes := []string{fmt.Sprintf("Искал на складе «%s» за последние %d дн.", p.WarehouseName, p.LookbackDays)}
	wait, err := bulkFetch(ctx, c, p.WarehouseID, bulkWaitStatuses, since, to)
	if err != nil {
		return append(notes, err.Error())
	}
	count := map[string]int{}
	for _, po := range wait {
		if name := bulkWaitNames[po.Status]; name != "" && hasSKU(po, skus) {
			count[name]++
		}
	}
	for name, n := range count {
		notes = append(notes, fmt.Sprintf("С этими SKU в статусе «%s»: %d — из него перевести нельзя.", name, n))
	}
	wide, err := bulkFetch(ctx, c, 0, bulkStatuses, now.AddDate(0, 0, -90), to)
	if err != nil {
		return append(notes, err.Error())
	}
	otherWh, old := map[string]int{}, 0
	for _, po := range wide {
		if _, ok, final := realStage(po); !ok || final != "" || !hasSKU(po, skus) {
			continue
		}
		switch wh := postingWarehouse(po); {
		case wh != p.WarehouseID:
			name := po.DeliveryMethod.Warehouse
			if name == "" {
				name = strconv.FormatInt(wh, 10)
			}
			otherWh[name]++
		case po.InProcessAt.Time.Before(since):
			old++
		}
	}
	for name, n := range otherWh {
		notes = append(notes, fmt.Sprintf("Есть на другом складе «%s»: %d — выберите этот склад в «Настройках».", name, n))
	}
	if old > 0 {
		notes = append(notes, fmt.Sprintf("Есть созданные раньше, чем %d дн. назад: %d — увеличьте «Смотреть заказы за последние» в «Настройках».", p.LookbackDays, old))
	}
	if len(count) == 0 && len(otherWh) == 0 && old == 0 {
		notes = append(notes, "Недоставленных заказов с этими SKU нет ни на одном складе за 90 дней — проверьте, что вписаны SKU Ozon (не артикулы).")
	}
	return notes
}

// BulkList — заказы склада с SKU из списка, которые ещё можно перевести дальше, и пояснения.
func (m *Manager) BulkList(ctx context.Context, id string) ([]*BulkOrder, []string, error) {
	p, c, err := m.bulkClient(id)
	if err != nil {
		return nil, nil, err
	}
	list, notes, err := m.bulkList(ctx, &p, c)
	if err == nil && len(list) == 0 && len(p.BulkSKUs) > 0 {
		notes = append(notes, m.bulkWhyEmpty(ctx, &p, c)...)
	}
	return list, notes, err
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
	list, _, err := m.bulkList(ctx, &p, c)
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
