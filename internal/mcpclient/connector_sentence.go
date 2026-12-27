package mcpclient

// connectorSentence is what the person is told about a connector that did not
// start. The warning that adds the row and every place that withdraws it use
// this one text.
func connectorSentence(name string) string {
	return "Check the connector " + name + ": Admin > Integrations > MCP servers. It did not start."
}
