package nexgo

import (
	"fmt"
	"net/http"
	"strings"
)

// maxParams bounds path parameters per route. Params live in a fixed array
// inside the pooled Ctx, so matching a route never allocates.
const maxParams = 16

type params struct {
	keys [maxParams]string
	vals [maxParams]string
	n    int
}

func (p *params) get(name string) string {
	for i := 0; i < p.n; i++ {
		if p.keys[i] == name {
			return p.vals[i]
		}
	}
	return ""
}

// Segment trie. Lookup walks the path one segment at a time with no
// allocations; static segments beat :params, which beat *wildcards, with
// backtracking so `/users/me` and `/users/:id` coexist.
type node struct {
	segment  string
	static   []*node
	param    *node
	wildcard *node
	name     string // param / wildcard name
	route    *route
}

const (
	mGet = iota
	mPost
	mPut
	mPatch
	mDelete
	mHead
	mOptions
	mCount
)

func methodIndex(m string) int {
	switch m {
	case http.MethodGet:
		return mGet
	case http.MethodPost:
		return mPost
	case http.MethodPut:
		return mPut
	case http.MethodPatch:
		return mPatch
	case http.MethodDelete:
		return mDelete
	case http.MethodHead:
		return mHead
	case http.MethodOptions:
		return mOptions
	}
	return -1
}

var methodNames = [mCount]string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}

type router struct {
	trees [mCount]*node
}

func (rt *router) add(method, path string, r *route) error {
	mi := methodIndex(method)
	if mi < 0 {
		return fmt.Errorf("nexgo: unsupported method %q", method)
	}
	if rt.trees[mi] == nil {
		rt.trees[mi] = &node{}
	}
	n := rt.trees[mi]
	rest := strings.Trim(path, "/")
	nParams := 0
	for rest != "" {
		var seg string
		seg, rest = cutSegment(rest)
		switch {
		case strings.HasPrefix(seg, ":"):
			name := seg[1:]
			if name == "" {
				return fmt.Errorf("nexgo: empty param name in %q", path)
			}
			if n.param == nil {
				n.param = &node{name: name}
			} else if n.param.name != name {
				return fmt.Errorf("nexgo: route %q: param :%s conflicts with existing :%s", path, name, n.param.name)
			}
			n = n.param
			nParams++
		case strings.HasPrefix(seg, "*"):
			if rest != "" {
				return fmt.Errorf("nexgo: wildcard must be the last segment in %q", path)
			}
			name := seg[1:]
			if name == "" {
				name = "*"
			}
			if n.wildcard == nil {
				n.wildcard = &node{name: name}
			}
			n = n.wildcard
			nParams++
		default:
			var child *node
			for _, c := range n.static {
				if c.segment == seg {
					child = c
					break
				}
			}
			if child == nil {
				child = &node{segment: seg}
				n.static = append(n.static, child)
			}
			n = child
		}
	}
	if nParams > maxParams {
		return fmt.Errorf("nexgo: route %q has more than %d params", path, maxParams)
	}
	if n.route != nil {
		return fmt.Errorf("nexgo: duplicate route %s %s", method, path)
	}
	n.route = r
	return nil
}

func cutSegment(path string) (seg, rest string) {
	if i := strings.IndexByte(path, '/'); i >= 0 {
		return path[:i], path[i+1:]
	}
	return path, ""
}

func (rt *router) find(method, path string, ps *params) *route {
	mi := methodIndex(method)
	if mi < 0 {
		return nil
	}
	root := rt.trees[mi]
	if root == nil {
		if mi == mHead { // HEAD falls back to GET, like net/http
			return rt.find(http.MethodGet, path, ps)
		}
		return nil
	}
	if len(path) > 0 && path[0] == '/' {
		path = path[1:]
	}
	if r := root.match(path, ps); r != nil {
		return r
	}
	if mi == mHead {
		ps.n = 0
		return rt.find(http.MethodGet, "/"+path, ps)
	}
	return nil
}

func (n *node) match(path string, ps *params) *route {
	if path == "" {
		if n.route != nil {
			return n.route
		}
		// "/files/" should still reach "/files/*path" with an empty wildcard.
		if n.wildcard != nil {
			ps.keys[ps.n], ps.vals[ps.n] = n.wildcard.name, ""
			ps.n++
			return n.wildcard.route
		}
		return nil
	}
	seg, rest := cutSegment(path)
	for _, c := range n.static {
		if c.segment == seg {
			if r := c.match(rest, ps); r != nil {
				return r
			}
			break
		}
	}
	if n.param != nil && seg != "" {
		mark := ps.n
		ps.keys[ps.n], ps.vals[ps.n] = n.param.name, seg
		ps.n++
		if r := n.param.match(rest, ps); r != nil {
			return r
		}
		ps.n = mark
	}
	if n.wildcard != nil {
		ps.keys[ps.n], ps.vals[ps.n] = n.wildcard.name, path
		ps.n++
		return n.wildcard.route
	}
	return nil
}

// allowed lists methods that would match path; used for 405 responses.
func (rt *router) allowed(path string) []string {
	var out []string
	var ps params
	for i, root := range rt.trees {
		if root == nil {
			continue
		}
		ps.n = 0
		p := strings.TrimPrefix(path, "/")
		if root.match(p, &ps) != nil {
			out = append(out, methodNames[i])
		}
	}
	return out
}
