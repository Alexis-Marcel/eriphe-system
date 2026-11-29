package main

import (
	"io"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// What the brain's node_read gives of the file a node carries, after its
// JSON (#830): a photo the user sent, a screenshot, is seen, not only
// named. A PDF and a text are read by their passages (node_passages.go);
// a PDF without any (a scan) is given whole when the brain's model reads
// PDFs. A recording or a video is named only. What it holds is the node's:
// read as the node is, its taint already said (readNodeFor).

const (
	// nodeImageMax is the largest image node_read gives as an image.
	nodeImageMax = 5 << 20
	// nodePDFMax is the largest scanned PDF node_read gives whole.
	nodePDFMax = 10 << 20
)

// nodeFileContent is what node_read gives of node id's file at its last
// version: an image, a scanned PDF whole, or nothing.
func (c *core) nodeFileContent(id string, version int, at string) []mcp.Content {
	if c.nodes == nil {
		return nil
	}
	id = strings.TrimSpace(id)
	if version != 0 {
		if d, err := c.nodes.Read(id, 0); err != nil || d.Version.N != version {
			return nil // an older version's file is not read here
		}
	}
	f, m, err := c.nodes.NodeFile(id)
	if err != nil {
		return nil
	}
	defer f.Close()
	switch nodefile.FileKind(m.FileType) {
	case "image":
		if m.FileSize > nodeImageMax {
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(f, nodeImageMax+1))
		if err != nil || len(data) > nodeImageMax {
			return nil
		}
		return []mcp.Content{&mcp.ImageContent{Data: data, MIMEType: m.FileType}}
	case "pdf":
		if strings.TrimSpace(at) != "" || m.FileSize > nodePDFMax || !c.brainReadsPDF() || len(c.nodes.FilePassages(m)) > 0 {
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(f, nodePDFMax+1))
		if err != nil || len(data) > nodePDFMax {
			return nil
		}
		return []mcp.Content{&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "eriphe://nodes/" + id,
			MIMEType: "application/pdf", Blob: data}}}
	}
	return nil
}

// brainReadsPDF tells whether the brain's agent reads a whole PDF a tool
// returns: its harness passes it on (harnesses.go) and its model reads it.
func (c *core) brainReadsPDF() bool {
	m := c.conf()
	b := m.brain()
	if b == nil {
		return false
	}
	_, a, err := m.agent(b.Agent)
	return err == nil && harnessOf(a.Runtime).PDFInToolResult &&
		modelCard(m.Providers[a.Provider].Kind, a.Runtime, a.Model).PDF
}
