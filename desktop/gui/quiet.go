package gui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/widget"
)

// Обновление виджетов только при изменении. Окно получает состояние каждую секунду, и любой Refresh —
// даже виджета, у которого ничего не поменялось, — заставляет перерисовать кадр. При программной
// отрисовке (Mesa llvmpipe — её включают на машинах, где видеокарта рисует белое окно) это постоянная
// нагрузка на процессор, пока окно открыто.

// setTitle — текст и цвет заголовка; перерисовка, только если что-то изменилось. Возвращает true, если
// перерисовка была.
func setTitle(t *canvas.Text, text string, c color.Color) bool {
	if t.Text == text && t.Color == c {
		return false
	}
	t.Text, t.Color = text, c
	t.Refresh()
	return true
}

// setLabel — текст и важность подписи; перерисовка, только если что-то изменилось.
func setLabel(l *widget.Label, text string, imp widget.Importance) bool {
	if l.Text == text && l.Importance == imp {
		return false
	}
	l.Importance = imp
	if l.Text != text {
		l.SetText(text) // SetText сам перерисовывает
	} else {
		l.Refresh()
	}
	return true
}

// setText — текст подписи; перерисовка, только если он изменился (Label.SetText перерисовывает всегда).
func setText(l *widget.Label, text string) bool {
	if l.Text == text {
		return false
	}
	l.SetText(text)
	return true
}

// setVisible — показать или спрятать. Show и Hide у виджетов сами ничего не делают, если состояние уже
// такое; функция нужна, чтобы итог считался один раз, а не «спрятать, затем снова показать».
func setVisible(o fyne.CanvasObject, visible bool) {
	if visible {
		o.Show()
	} else {
		o.Hide()
	}
}

// setButtonText — подпись кнопки; перерисовка, только если подпись изменилась.
func setButtonText(b *widget.Button, text string) bool {
	if b.Text == text {
		return false
	}
	b.SetText(text)
	return true
}
