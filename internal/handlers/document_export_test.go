package handlers

import (
	"testing"

	"inventory-saas/internal/models"
)

func TestDocumentImportCSV(t *testing.T) {
	lines := []models.DocumentLine{
		{ProductID: "TEE-NVY-L", Barcode: "2000000000039", Name: "Tee", Qty: models.WholeQty(4)},
		{ProductID: "A,B", Barcode: "2000000000046", Name: "Comma", Qty: models.WholeQty(12)},
	}
	for byBarcode, want := range map[bool]string{
		false: "TEE-NVY-L,4\r\n\"A,B\",12\r\n",
		true:  "2000000000039,4\r\n2000000000046,12\r\n",
	} {
		got, err := documentImportCSV(lines, byBarcode)
		if err != nil || string(got) != want {
			t.Errorf("byBarcode=%v: got %q, err %v", byBarcode, got, err)
		}
	}
	if _, err := documentImportCSV(nil, false); err == nil {
		t.Error("an empty document must not produce a file")
	}
	// A partial file would silently receive less stock, so fail instead.
	if _, err := documentImportCSV([]models.DocumentLine{{ProductID: "X", Name: "No barcode", Qty: models.WholeQty(1)}}, true); err == nil {
		t.Error("a line without a barcode must fail the barcode export")
	}
	if got := safeFilenamePart(`GR/1 "x"`); got != "GR-1--x-" {
		t.Errorf("safeFilenamePart = %q", got)
	}
}
