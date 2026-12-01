package gui

import (
	"image/color"
	"testing"

	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

func TestSetHelpersRedrawOnlyOnChange(t *testing.T) {
	test.NewTempApp(t)

	l := widget.NewLabel("a")
	if setText(l, "a") {
		t.Fatal("setText: тот же текст — перерисовки быть не должно")
	}
	if !setText(l, "b") || l.Text != "b" {
		t.Fatalf("setText: новый текст не применён: %q", l.Text)
	}
	if setLabel(l, "b", l.Importance) {
		t.Fatal("setLabel: ничего не изменилось — перерисовки быть не должно")
	}
	if !setLabel(l, "b", widget.DangerImportance) || l.Importance != widget.DangerImportance {
		t.Fatal("setLabel: важность не применена")
	}
	if !setLabel(l, "c", widget.DangerImportance) || l.Text != "c" {
		t.Fatal("setLabel: текст не применён")
	}

	title := canvas.NewText("x", color.White)
	if setTitle(title, "x", color.White) {
		t.Fatal("setTitle: ничего не изменилось — перерисовки быть не должно")
	}
	if !setTitle(title, "x", color.Black) || title.Color != color.Black {
		t.Fatal("setTitle: цвет не применён")
	}

	b := widget.NewButton("k", nil)
	if setButtonText(b, "k") {
		t.Fatal("setButtonText: та же подпись — перерисовки быть не должно")
	}
	if !setButtonText(b, "m") || b.Text != "m" {
		t.Fatal("setButtonText: подпись не применена")
	}

	setVisible(b, false)
	if b.Visible() {
		t.Fatal("setVisible(false) не спрятал")
	}
	setVisible(b, true)
	if !b.Visible() {
		t.Fatal("setVisible(true) не показал")
	}
}

func TestPowerButtonSkipsSameState(t *testing.T) {
	test.NewTempApp(t)
	p := newPowerButton(nil)
	p.SetState("connected")
	// Метка: если SetState с тем же состоянием что-то перекрашивает, она пропадёт
	sentinel := color.RGBA{1, 2, 3, 255}
	p.halo.FillColor = sentinel
	p.SetState("connected")
	if p.halo.FillColor != sentinel {
		t.Fatal("то же состояние перекрасило кнопку")
	}
	p.SetState("stopped")
	if p.halo.FillColor == sentinel || p.state != "stopped" {
		t.Fatal("новое состояние не применено")
	}
}

func TestShowWakesPolling(t *testing.T) {
	u := &UI{wake: make(chan struct{}, 1)}
	u.setVisible(true)
	if !u.visible || !u.shown.Load() {
		t.Fatal("окно показано, а флаги нет")
	}
	select {
	case <-u.wake:
	default:
		t.Fatal("показ окна не разбудил опрос")
	}
	// Повторный показ при уже разбуженном опросе не блокируется
	u.setVisible(true)
	u.setVisible(true)
	u.setVisible(false)
	if u.visible || u.shown.Load() {
		t.Fatal("окно спрятано, а флаги нет")
	}
}
