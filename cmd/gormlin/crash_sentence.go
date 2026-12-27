package main

// crashReportSentence is what the person is told when the last session
// crashed and left a report file. Every crash row says it the same way.
func crashReportSentence(file string) string {
	return "Gormlin closed unexpectedly last time. Open an issue at github.com/jeffpierce/gormlin and attach this crash report: " + file
}

// crashNoFileSentence is the same for a crash the system recorded without a
// file Gormlin can name.
func crashNoFileSentence() string {
	return "Gormlin closed unexpectedly last time. Open an issue at github.com/jeffpierce/gormlin and say what you were doing."
}
