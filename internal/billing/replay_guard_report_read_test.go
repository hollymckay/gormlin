package billing

import (
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

func readTestRow(day time.Time, amount, project string) seam.BillingRow {
	return seam.BillingRow{WindowStart: day, WindowEnd: day.AddDate(0, 0, 1),
		Money: seam.BillingMoney{Amount: amount, Currency: "USD"}, Dimensions: map[string]string{"project_id": project}}
}

func seedReportReadRows(b *book) error {
	start := time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)
	report := seam.BillingReport{ID: "report-1", SourceDigest: "digest-1", WindowStart: start, ObservedAt: start,
		WindowEnd: start.AddDate(0, 0, 1), RowCount: 3, Rows: []seam.BillingRow{
			readTestRow(start, "0.1", "p0"), readTestRow(start, "0.2", "p1"), readTestRow(start, "-0.25", "p2"),
		}, PageSHA256: []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, Totals: []seam.BillingMoney{{Amount: "0.05", Currency: "USD"}}}
	return b.save(report)
}
