package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sbroekhoven/redirects"
)

func TestPrintTextErrors(t *testing.T) {
	var out, errOut bytes.Buffer
	data := &redirects.Data{
		Warnings:     []string{"no scheme given, assumed http://"},
		Error:        true,
		ErrorMessage: "boom",
	}
	printText(&out, &errOut, data, painter{})
	if out.Len() != 0 {
		t.Errorf("stdout got %q", out.String())
	}
	if got := errOut.String(); !strings.Contains(got, "warning: no scheme") || !strings.Contains(got, "error: boom") {
		t.Errorf("stderr got %q", got)
	}
}

func TestPrintMarkdownEscapes(t *testing.T) {
	var out bytes.Buffer
	data := &redirects.Data{
		URL: "http://example.com/?a=1|2`x",
		Redirects: []*redirects.Redirects{
			{StatusCode: 200, Protocol: "HTTP/1.1", TLSVersion: "N/A", URL: "http://example.com/?a=1|2`x"},
		},
	}
	printMarkdown(&out, data)
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "| 1 ") {
			// 6 unescaped pipes means exactly 5 columns
			if n := strings.Count(line, "|") - strings.Count(line, `\|`); n != 6 {
				t.Errorf("row has %d column separators: %s", n, line)
			}
			if strings.Count(line, "`") != 2 {
				t.Errorf("row has a stray backtick: %s", line)
			}
		}
	}
}
