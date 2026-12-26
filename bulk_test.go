package main

import (
	"context"
	"strings"
	"testing"
)

func bulkSetup(t *testing.T, live bool) (*Manager, string, *MockOzon) {
	t.Helper()
	dir := t.TempDir()
	store := LoadStore(dir)
	id := store.Active
	store.Update(id, func(p *Profile) { p.Live, p.BulkSKUs = live, []int64{mockSKU1} })
	mocks := NewMockRegistry()
	m := mocks.Get(id)
	m.OrderEvery = 0
	return NewManager(dir, store, mocks), id, m
}

func items(t *testing.T, mgr *Manager, id string, pns ...string) []BulkItem {
	t.Helper()
	list, _, err := mgr.BulkList(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var out []BulkItem
	for _, pn := range pns {
		for _, o := range list {
			if o.PostingNumber == pn {
				out = append(out, BulkItem{pn, o.Stage})
			}
		}
	}
	return out
}

func move(t *testing.T, mgr *Manager, id string, it []BulkItem, deliver bool) []BulkResult {
	t.Helper()
	res, err := mgr.BulkMove(context.Background(), id, it, deliver)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// Переводятся только отмеченные заказы, по одному шагу за нажатие.
func TestBulkSteps(t *testing.T) {
	mgr, id, m := bulkSetup(t, true)
	a, b, other := m.AddPosting("single"), m.AddPosting("single"), m.AddPosting("single")
	for _, want := range []string{"awaiting_deliver", "delivering", "driver_pickup"} {
		for _, r := range move(t, mgr, id, items(t, mgr, id, a.PostingNumber, b.PostingNumber), false) {
			if !r.OK {
				t.Fatal(r.Text)
			}
		}
		if a.Status != want || b.Status != want || other.Status != "awaiting_packaging" {
			t.Fatalf("ожидали %s: %s, %s, неотмеченный %s", want, a.Status, b.Status, other.Status)
		}
	}
	move(t, mgr, id, items(t, mgr, id, a.PostingNumber, b.PostingNumber), false)
	if !delivered(a) || !delivered(b) {
		t.Fatalf("не доставлены: %s, %s", a.Substatus, b.Substatus)
	}
	list, _, _ := mgr.BulkList(context.Background(), id)
	if len(list) != 1 || list[0].PostingNumber != other.PostingNumber {
		t.Fatalf("доставленные должны уйти из списка, осталось %d", len(list))
	}
}

// Старая отметка не переводит заказ на второй шаг.
func TestBulkStaleSelection(t *testing.T) {
	mgr, id, m := bulkSetup(t, true)
	a := m.AddPosting("single")
	it := items(t, mgr, id, a.PostingNumber)
	move(t, mgr, id, it, false)
	res := move(t, mgr, id, it, false)
	if res[0].OK || a.Status != "awaiting_deliver" {
		t.Fatalf("повтор не должен двигать заказ: %v %s", res, a.Status)
	}
}

// Ozon после «Курьер в пути» может по-прежнему показывать «доставляется» — этап помним сами.
func TestBulkRemembersLastMile(t *testing.T) {
	mgr, id, m := bulkSetup(t, true)
	m.LastMileState = [2]string{"delivering", "posting_something_else"}
	a := m.AddPosting("single")
	for i := 0; i < 3; i++ {
		move(t, mgr, id, items(t, mgr, id, a.PostingNumber), false)
	}
	list, _, _ := mgr.BulkList(context.Background(), id)
	if len(list) != 1 || list[0].Stage != StageLastMile {
		t.Fatalf("ожидали этап «Курьер в пути»: %+v", list)
	}
}

// «Сразу доставлен» — только из «Доставляется»; ошибка одного заказа не мешает остальным; пачки по 20.
func TestBulkDeliverAndErrors(t *testing.T) {
	mgr, id, m := bulkSetup(t, true)
	var pns []string
	var ps []*Posting
	for i := 0; i < 23; i++ {
		p := m.AddPosting("single")
		ps, pns = append(ps, p), append(pns, p.PostingNumber)
	}
	if res := move(t, mgr, id, items(t, mgr, id, pns[0]), true); res[0].OK || ps[0].Status != "awaiting_packaging" {
		t.Fatal("из «Ожидает сборки» сразу доставить нельзя")
	}
	move(t, mgr, id, items(t, mgr, id, pns...), false)
	m.BadPostings = map[string]bool{pns[3]: true}
	bad := 0
	for _, r := range move(t, mgr, id, items(t, mgr, id, pns...), false) {
		if !r.OK {
			bad++
		}
	}
	if bad != 1 || ps[22].Status != "delivering" || ps[3].Status != "awaiting_deliver" {
		t.Fatalf("ошибок %d, %s, %s", bad, ps[22].Status, ps[3].Status)
	}
	m.BadPostings = nil
	move(t, mgr, id, items(t, mgr, id, pns[0]), true)
	if !delivered(ps[0]) {
		t.Fatalf("не доставлен: %s/%s", ps[0].Status, ps[0].Substatus)
	}
}

// В тестовом режиме в Ozon ничего не уходит.
func TestBulkTestMode(t *testing.T) {
	mgr, id, m := bulkSetup(t, false)
	a := m.AddPosting("single")
	res := move(t, mgr, id, items(t, mgr, id, a.PostingNumber), false)
	if !res[0].OK || a.Status != "awaiting_packaging" || m.Calls["/v4/posting/fbs/ship"] != 0 {
		t.Fatalf("тестовый режим изменил Ozon: %v %s", res, a.Status)
	}
}

// В список попадают только заказы из одного товара (1 шт.) с SKU из списка.
func TestBulkOnlySingleSKU(t *testing.T) {
	mgr, id, m := bulkSetup(t, true)
	one := m.AddPosting("single")
	pair, double := m.AddPosting("target"), m.AddPosting("double")
	list, _, err := mgr.BulkList(context.Background(), id)
	if err != nil || len(list) != 1 || list[0].PostingNumber != one.PostingNumber {
		t.Fatalf("ожидали один заказ: %v %+v", err, list)
	}
	res := move(t, mgr, id, []BulkItem{{pair.PostingNumber, 0}, {double.PostingNumber, 0}}, false)
	if res[0].OK || res[1].OK || pair.Status != "awaiting_packaging" || double.Status != "awaiting_packaging" {
		t.Fatalf("чужие заказы не трогаем: %v", res)
	}
}

func TestParseSKUs(t *testing.T) {
	got, err := parseSKUs("111, 222\n333;111  ")
	if err != nil || len(got) != 3 || got[2] != 333 {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := parseSKUs("12a"); err == nil {
		t.Fatal("ожидали ошибку")
	}
}

// Пустой список объясняется: другой склад, старый заказ, несколько товаров.
func TestBulkExplainsEmpty(t *testing.T) {
	mgr, id, m := bulkSetup(t, true)
	other := m.AddPosting("single")
	other.DeliveryMethod.WarehouseID, other.DeliveryMethod.Warehouse = mockWarehouseID+1, "Второй"
	m.AddPosting("double")
	list, notes, err := mgr.BulkList(context.Background(), id)
	text := strings.Join(notes, "\n")
	if err != nil || len(list) != 0 || !strings.Contains(text, "«Второй»: 1") || !strings.Contains(text, "больше 1 шт.: 1") {
		t.Fatalf("%v %d %s", err, len(list), text)
	}
}
