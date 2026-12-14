package main

import (
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tools that go on the web. A server runs on its own side, out of the
// relay that holds the walls (task_wall.go): one that reads any address it
// is given is a way out to the Internet, whatever its case. The user says so
// in Settings → Tools (the tool's access page): its reads are then the web
// researches' own, where nothing of the user's is at hand (web_research.go),
// and anyone else asks for each, the whole call on the card.
//
// A new tool starts with what it says of itself (openWorldHint on a read):
// a hint, often wide, that the user corrects (pool.pinned). So the researches are lent
// only what the user marked: a tool marked by its hint may hold the
// user's data.

const toolWebSchema = `CREATE TABLE IF NOT EXISTS tool_web (
	server  TEXT PRIMARY KEY,
	web     INTEGER NOT NULL,
	by      TEXT NOT NULL,
	updated INTEGER NOT NULL
);`

func init() { extraSchema = append(extraSchema, toolWebSchema) }

const (
	webByUser = "user" // Settings → Tools
	webByHint = "hint" // its openWorldHint, when it was added
)

// toolWeb tells whether a server goes on the web, and who said it ("" when
// no one did: it does not).
func (s *Store) toolWeb(server string) (web bool, by string) {
	s.db.QueryRow(`SELECT web, by FROM tool_web WHERE server = ?`, server).Scan(&web, &by)
	return web, by
}

func (s *Store) goesOnWeb(server string) bool {
	web, _ := s.toolWeb(server)
	return web
}

func (s *Store) setToolWeb(server string, web bool, by string) error {
	_, err := s.db.Exec(`INSERT INTO tool_web (server, web, by, updated) VALUES (?, ?, ?, ?)
		ON CONFLICT(server) DO UPDATE SET web = excluded.web, by = excluded.by, updated = excluded.updated`,
		server, web, by, time.Now().Unix())
	return err
}

// forgetToolWeb drops a removed server's mark: its name may go to another.
func (s *Store) forgetToolWeb(server string) {
	s.db.Exec(`DELETE FROM tool_web WHERE server = ?`, server)
}

// hintsWeb tells whether a server's tools say they read the open web.
func hintsWeb(tools []*mcp.Tool) bool {
	for _, t := range tools {
		if a := t.Annotations; a != nil && a.ReadOnlyHint && a.OpenWorldHint != nil && *a.OpenWorldHint {
			return true
		}
	}
	return false
}
