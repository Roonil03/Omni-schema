package codec

import (
	"fmt"
	"testing"

	"omni-schema/internal/uir"
)

func TestAvroReportBoundsDenseRecordAnalysis(t *testing.T) {
	root := uir.NewNode(uir.TypeArray, "Root", nil)
	first := uir.NewNode(uir.TypeMap, "0", nil)
	for i := 0; i < 3000; i++ {
		first.AddChild(uir.NewNode(uir.TypeInt64, fmt.Sprint(i), int64(1)))
	}
	root.AddChild(first)
	for i := 1; i < 3000; i++ {
		root.AddChild(uir.NewNode(uir.TypeMap, fmt.Sprint(i), nil))
	}
	report := &uir.ConversionReport{}
	AnalyzeConversion("json", "avro", root, root, report)
	if report.Kind != uir.ConversionUnsupported || !report.Lossy || len(report.Entries) != 1 || report.Entries[0].Category != "report_limit" || report.Omitted != 0 {
		t.Fatalf("dense Avro analysis should stop before the quadratic pass: %+v", report)
	}
}
