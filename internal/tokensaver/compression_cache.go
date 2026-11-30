package tokensaver

import (
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"hash"
	"sync"
)

const (
	compressionCacheMaxEntries = 256
	compressionCacheMaxBytes   = 8 * 1024 * 1024
	compressionCacheMaxInput   = 1024 * 1024
)

type compressionCacheEntry struct {
	key   [sha256.Size]byte
	text  string
	bytes int
}

type compressionTextCache struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]*list.Element
	order   list.List
	bytes   int
}

var compressedTextCache = compressionTextCache{
	entries: make(map[[sha256.Size]byte]*list.Element),
}

func (c *compressionTextCache) get(key [sha256.Size]byte) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.entries[key]
	if !ok {
		return "", false
	}
	c.order.MoveToFront(element)
	return element.Value.(compressionCacheEntry).text, true
}

func (c *compressionTextCache) put(key [sha256.Size]byte, text string) {
	if len(text) > compressionCacheMaxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.entries[key]; ok {
		entry := element.Value.(compressionCacheEntry)
		c.bytes -= entry.bytes
		c.order.Remove(element)
		delete(c.entries, key)
	}
	entry := compressionCacheEntry{key: key, text: text, bytes: len(text)}
	element := c.order.PushFront(entry)
	c.entries[key] = element
	c.bytes += entry.bytes
	for c.order.Len() > compressionCacheMaxEntries || c.bytes > compressionCacheMaxBytes {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		old := oldest.Value.(compressionCacheEntry)
		c.bytes -= old.bytes
		delete(c.entries, old.key)
		c.order.Remove(oldest)
	}
}

func compressionCacheKey(text, command string, cfg RTKConfig) ([sha256.Size]byte, bool) {
	if len(text) > compressionCacheMaxInput {
		return [sha256.Size]byte{}, false
	}
	config, err := json.Marshal(cfg)
	if err != nil {
		return [sha256.Size]byte{}, false
	}
	h := sha256.New()
	writeCachePart(h, text)
	writeCachePart(h, command)
	writeCachePart(h, string(config))
	var key [sha256.Size]byte
	copy(key[:], h.Sum(nil))
	return key, true
}

func writeCachePart(h hash.Hash, value string) {
	var length [8]byte
	binary.LittleEndian.PutUint64(length[:], uint64(len(value)))
	_, _ = h.Write(length[:])
	_, _ = h.Write([]byte(value))
}

func cachedCompressText(text, command string, cfg RTKConfig) string {
	key, cacheable := compressionCacheKey(text, command, cfg)
	if !cacheable {
		return CompressTextDetailedWithCommand(text, command, cfg).Text
	}
	if cached, ok := compressedTextCache.get(key); ok {
		return cached
	}
	compressed := CompressTextDetailedWithCommand(text, command, cfg).Text
	compressedTextCache.put(key, compressed)
	return compressed
}
