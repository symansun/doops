package agentserver

import (
	"fmt"
	"net/http"
)

const GitTunnelChunkBytes = 256 << 10

type GitHTTPRequestParams struct {
	Method        string              `json:"method"`
	Path          string              `json:"path"`
	RawQuery      string              `json:"raw_query"`
	Header        map[string][]string `json:"header,omitempty"`
	ContentLength int64               `json:"content_length"`
}

func HeadersFromJSON(v interface{}) http.Header {
	out := http.Header{}
	switch typed := v.(type) {
	case map[string]interface{}:
		for key, rawValues := range typed {
			switch values := rawValues.(type) {
			case []interface{}:
				for _, value := range values {
					out.Add(key, fmt.Sprint(value))
				}
			case []string:
				for _, value := range values {
					out.Add(key, value)
				}
			case string:
				out.Add(key, values)
			}
		}
	case map[string][]string:
		for key, values := range typed {
			for _, value := range values {
				out.Add(key, value)
			}
		}
	}
	return out
}
