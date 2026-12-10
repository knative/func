package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	fn "knative.dev/func/pkg/functions"
)

var functionStateTemplate = &mcp.ResourceTemplate{
	URITemplate: "func://function{?path}",
	Name:        "Current Function State",
	Description: "Function configuration (func.yaml) at the given absolute path (URL-encoded), e.g. func://function?path=%2Fhome%2Fuser%2Fmy-function",
	MIMEType:    "application/json",
}

func (s *Server) functionStateHandler(ctx context.Context, r *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	var (
		uri   = r.Params.URI
		u     *url.URL
		f     fn.Function
		state []byte
		err   error
	)
	if u, err = url.Parse(uri); err != nil {
		return newErrorResult(uri, err), nil
	}
	path := u.Query().Get("path")
	if err = validatePath(path); err != nil {
		return newErrorResult(uri, err), nil
	}
	if f, err = fn.NewFunction(path); err != nil {
		return newErrorResult(uri, err), nil
	}
	if !f.Initialized() {
		return newErrorResult(uri, fmt.Errorf("no Function found at %q", path)), nil
	}
	if state, err = json.MarshalIndent(f, "", "  "); err != nil {
		return nil, err
	}

	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
		URI:      uri,
		MIMEType: "application/json",
		Text:     string(state),
	}}}, nil
}
