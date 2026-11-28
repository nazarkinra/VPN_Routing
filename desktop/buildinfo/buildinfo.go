// Package buildinfo — версия ПК-версии. Отдельный пакет, чтобы установщик знал версию, не подключая ядро Xray.
package buildinfo

const (
	// VersionCode растёт с каждым выпуском; по нему решается, новее ли опубликованная версия.
	VersionCode = 13
	VersionName = "2.4"
)
