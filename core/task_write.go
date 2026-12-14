package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// Where a task writes (#866): any node of the graph, as the user would ask
// it to; every write is a version of the node, by its author, so nothing is
// lost. What holds for its own node holds for every node it writes
// (task_nodes.go): the version expected, the owner's marks and code's values
// kept, its author, never an archived node; it never archives, approves or
// closes one.

// writable is the node a task may write: id, its own when id is empty;
// an error with a hint when it may not.
func (c *core) writable(w nodeWriter, id string) (string, error) {
	if c.nodes == nil {
		return "", errNoGraph
	}
	id = strings.TrimSpace(id)
	if id == "" {
		id = w.node
	}
	if id == "" {
		return "", errors.New("this task has no node")
	}
	sum, err := c.nodes.Get(id)
	if errors.Is(err, nodestore.ErrNotFound) {
		return "", fmt.Errorf("no node %s: node_find finds it", id)
	}
	if err != nil {
		return "", err
	}
	if !sum.Archived.IsZero() {
		return "", fmt.Errorf("node %s is archived: an archived node is never written; say what you found in your node", id)
	}
	if w.node == "" {
		return "", errors.New("this task has no node")
	}
	return id, nil
}

// launchNode is the node a task was launched for: its node's parent when
// its node is its own (opened for it by code, as its author); "" for a
// skill's run (its home node), a step (its step node), or a node at the
// top.
func (c *core) launchNode(w nodeWriter) string {
	if w.node == "" || c.runOfTask(w.task) != nil || c.firstAuthor(w.node) != "task:"+w.task {
		return ""
	}
	sum, err := c.nodes.Get(w.node)
	if err != nil {
		return ""
	}
	return sum.Parent
}

// firstAuthor is who made node id's first version; "" when not known.
func (c *core) firstAuthor(id string) string {
	vs, err := c.nodes.Versions(id)
	if err != nil || len(vs) == 0 {
		return ""
	}
	return vs[0].Author
}
