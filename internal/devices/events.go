package devices

import "sync"

// Button events are an ordered stream, not snapshot invalidations. There is no
// fixed buffer that drops repeated clicks. Consumers drain a queue and cancel
// their subscription when the HAP server stops; no historical event is replayed.
type eventQueue struct {
	mu      sync.Mutex
	pending []DeviceEvent
	wake    chan struct{}
	done    chan struct{}
	out     chan DeviceEvent
	once    sync.Once
}

func newEventQueue() *eventQueue {
	q := &eventQueue{wake: make(chan struct{}, 1), done: make(chan struct{}), out: make(chan DeviceEvent)}
	go func() {
		defer close(q.out)
		for {
			select {
			case <-q.done:
				return
			case <-q.wake:
			}
			for {
				q.mu.Lock()
				if len(q.pending) == 0 {
					q.mu.Unlock()
					break
				}
				e := q.pending[0]
				q.pending[0] = DeviceEvent{}
				q.pending = q.pending[1:]
				q.mu.Unlock()
				select {
				case <-q.done:
					return
				case q.out <- e:
				}
			}
		}
	}()
	return q
}
func (q *eventQueue) push(e DeviceEvent) {
	q.mu.Lock()
	q.pending = append(q.pending, e)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}
func (q *eventQueue) close() { q.once.Do(func() { close(q.done) }) }
func (s *Set) SubscribeEvents() (<-chan DeviceEvent, func()) {
	q := newEventQueue()
	r := s.runtime
	r.mu.Lock()
	r.eventListeners[q] = s
	r.mu.Unlock()
	return q.out, func() { r.mu.Lock(); delete(r.eventListeners, q); r.mu.Unlock(); q.close() }
}
func (r *Runtime) emitEntityEvent(entity, previous Entity) {
	if entity.State == previous.State || !online(entity) || entity.Attributes["event_type"] == nil {
		return
	}
	for q, set := range r.eventListeners {
		for _, d := range set.devices {
			for _, c := range d.capabilities {
				if c.eventValue != nil && c.readID == entity.ID && c.eventType == entity.Attributes["event_type"] {
					q.push(DeviceEvent{DeviceID: d.definition.ID, Capability: c.spec.ID, Value: *c.eventValue, Timestamp: entity.State})
				}
			}
		}
	}
}
