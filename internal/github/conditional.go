package github

import (
	"bytes"
	"compress/flate"
	"container/list"
	"encoding/json"
	"io"
	"net/url"
	"strings"
)

const (
	maxCachedPagesPerPool = 512
	maxCachedBytesPerPool = 8 << 20
)

type pageKey struct{ root, url string }

const (
	activePool = iota
	historyPool
)

type cachedPage struct {
	pool                 int
	key                  pageKey
	finalURL, etag, next string
	body                 []byte
	compressed           bool
}

func (p cachedPage) decode(out any) error {
	if !p.compressed {
		return json.Unmarshal(p.body, out)
	}
	reader := flate.NewReader(bytes.NewReader(p.body))
	defer reader.Close()
	if raw, ok := out.(*json.RawMessage); ok && raw != nil {
		// Cached pages were validated as JSON before compression.
		body, err := io.ReadAll(reader)
		if err == nil {
			*raw = body
		}
		return err
	}
	return json.NewDecoder(reader).Decode(out)
}

func sameValidator(a, b string) bool {
	return strings.TrimPrefix(a, "W/") == strings.TrimPrefix(b, "W/")
}

type pagePool struct {
	lru   list.List
	bytes int
}

type pageCache struct {
	pages          map[pageKey]*list.Element
	inventories    map[string]map[string]bool
	pools          [2]pagePool
	historyEncoder *flate.Writer
}

// EnableConditionalReads keeps validators and bodies for this controller's credential.
// Its scoped clients share the cache and use it serially.
func (c *Client) EnableConditionalReads() {
	if c.token != "" {
		c.pages = &pageCache{pages: make(map[pageKey]*list.Element), inventories: make(map[string]map[string]bool)}
	}
}

func (c *pageCache) get(k pageKey) (cachedPage, bool) {
	el, ok := c.pages[k]
	if !ok {
		return cachedPage{}, false
	}
	page := el.Value.(cachedPage)
	c.pools[page.pool].lru.MoveToFront(el)
	return page, true
}

func (c *pageCache) save(page cachedPage) {
	c.remove(c.pages[page.key])
	if page.etag == "" {
		return
	}
	if page.pool == historyPool && !page.compressed && len(page.body) >= 4<<10 {
		c.compressHistory(&page)
	}
	if len(page.body) > maxCachedBytesPerPool {
		return
	}
	pool := &c.pools[page.pool]
	for pool.lru.Len() >= maxCachedPagesPerPool || pool.bytes+len(page.body) > maxCachedBytesPerPool {
		c.remove(pool.lru.Back())
	}
	c.pages[page.key] = pool.lru.PushFront(page)
	pool.bytes += len(page.body)
}

// Keep the original JSON and pagination metadata within the history cache's byte budget.
func (c *pageCache) compressHistory(page *cachedPage) {
	var buffer bytes.Buffer
	if c.historyEncoder == nil {
		c.historyEncoder, _ = flate.NewWriter(&buffer, flate.BestSpeed)
	} else {
		c.historyEncoder.Reset(&buffer)
	}
	_, err := c.historyEncoder.Write(page.body)
	closeErr := c.historyEncoder.Close()
	// Release the per-page buffer while keeping the encoder's workspace.
	c.historyEncoder.Reset(io.Discard)
	if err == nil && closeErr == nil && buffer.Len() < len(page.body) {
		page.body = bytes.Clone(buffer.Bytes())
		page.compressed = true
	}
}

func (c *pageCache) remove(el *list.Element) {
	if el != nil {
		page := el.Value.(cachedPage)
		delete(c.pages, page.key)
		pool := &c.pools[page.pool]
		pool.bytes -= len(page.body)
		pool.lru.Remove(el)
	}
}

func (c *pageCache) prune(root string, seen map[string]bool) {
	for k, el := range c.pages {
		if k.root == root && !seen[k.url] {
			c.remove(el)
		}
	}
}

func (c *pageCache) invalidate(raw string) {
	if !c.invalidateRepoURL(raw) {
		c.clear()
	}
}

func (c *pageCache) invalidateRepoURL(raw string) bool {
	u, err := url.Parse(raw)
	if err == nil {
		if parts := strings.SplitN(u.Path, "/", 5); len(parts) >= 4 && parts[1] == "repos" {
			c.invalidateRepo(parts[2] + "/" + parts[3])
			return true
		}
	}
	return false
}

func (c *pageCache) clear() {
	clear(c.pages)
	clear(c.inventories)
	c.pools = [2]pagePool{}
}

func (c *pageCache) invalidateRepo(repo string) {
	prefix := "/repos/" + strings.ToLower(repo) + "/"
	for k, el := range c.pages {
		u, err := url.Parse(k.root)
		if err == nil && strings.HasPrefix(strings.ToLower(u.Path), prefix) {
			c.remove(el)
		}
	}
}

func (c *pageCache) setInventory(key string, repos []Repo) {
	next := make(map[string]bool, len(repos))
	for _, repo := range repos {
		next[repo.Name] = repo.Private
	}
	for name, private := range c.inventories[key] {
		if listed, ok := next[name]; !ok || listed != private {
			c.invalidateRepo(name)
		}
	}
	c.inventories[key] = next
}
