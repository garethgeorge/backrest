package oplog

import (
	"errors"
	"sync"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/eventemitter"
	"google.golang.org/protobuf/proto"
)

type OperationEvent int

const (
	OPERATION_ADDED OperationEvent = iota
	OPERATION_UPDATED
	OPERATION_DELETED
)

var (
	ErrStopIteration = errors.New("stop iteration")
	ErrNotExist      = errors.New("operation does not exist")
	ErrExist         = errors.New("operation already exists")
	ErrNoResults     = errors.New("no results found")
)

// OpEvent is emitted to subscribers when operations are added, updated, or
// deleted in the OpLog.
type OpEvent struct {
	Ops   []*v1.Operation
	Event OperationEvent
}

// OpSubscription receives OpEvents buffered in FIFO order.
type OpSubscription = eventemitter.BufferedSubscription[OpEvent]

type OpLog struct {
	store   OpStore
	writeMu sync.Mutex
	events  eventemitter.BufferedEventEmitter[OpEvent]
}

func NewOpLog(store OpStore) (*OpLog, error) {
	return &OpLog{store: store}, nil
}

func (o *OpLog) notify(ops []*v1.Operation, event OperationEvent) {
	if len(ops) == 0 || !o.events.HasSubscribers() {
		return
	}
	cloned := make([]*v1.Operation, len(ops))
	for i, op := range ops {
		cloned[i] = proto.Clone(op).(*v1.Operation)
	}
	o.events.Emit(OpEvent{Ops: cloned, Event: event})
}

func (o *OpLog) Query(q Query, f func(*v1.Operation) error) error {
	return o.store.Query(q, f)
}

func (o *OpLog) QueryMetadata(q Query, f func(OpMetadata) error) error {
	return o.store.QueryMetadata(q, f)
}

func (o *OpLog) FindOneMetadata(q Query) (OpMetadata, error) {
	var found OpMetadata
	err := o.store.QueryMetadata(q, func(op OpMetadata) error {
		if found.ID != 0 {
			return errors.New("more than one operation found")
		}
		found = op
		return nil
	})
	if err != nil {
		return OpMetadata{}, err
	}
	if found.ID == 0 {
		return OpMetadata{}, ErrNoResults
	}
	return found, nil
}

// Subscribe returns an unbounded FIFO subscription for operation events.
func (o *OpLog) Subscribe() *OpSubscription {
	return o.events.Subscribe()
}

// SubscribeWithLimit returns a FIFO subscription that evicts and closes itself
// if its unread buffer reaches maxLen (0 = unbounded).
func (o *OpLog) SubscribeWithLimit(maxLen int) *OpSubscription {
	return o.events.SubscribeWithLimit(maxLen)
}

// Unsubscribe removes sub and closes its Ready() channel.
func (o *OpLog) Unsubscribe(sub *OpSubscription) {
	o.events.Unsubscribe(sub)
}

func (o *OpLog) Get(opID int64) (*v1.Operation, error) {
	return o.store.Get(opID)
}

func (o *OpLog) Add(ops ...*v1.Operation) error {
	for _, o := range ops {
		if o.Id != 0 || o.Modno != 0 {
			return errors.New("operation already has an ID or Modno, OpLog.Add is expected to set the ID/Modno")
		}
	}

	o.writeMu.Lock()
	defer o.writeMu.Unlock()

	if err := o.store.Add(ops...); err != nil {
		return err
	}

	o.notify(ops, OPERATION_ADDED)
	return nil
}

func (o *OpLog) Update(ops ...*v1.Operation) error {
	for _, o := range ops {
		if o.Id == 0 {
			return errors.New("operation does not have an ID, OpLog.Update is expected to have an ID")
		}
	}

	o.writeMu.Lock()
	defer o.writeMu.Unlock()

	if err := o.store.Update(ops...); err != nil {
		return err
	}

	o.notify(ops, OPERATION_UPDATED)
	return nil
}

func (o *OpLog) Set(ops ...*v1.Operation) error {
	o.writeMu.Lock()
	defer o.writeMu.Unlock()

	isNew := make([]bool, len(ops))
	for i, op := range ops {
		isNew[i] = op.Id == 0
	}
	if err := o.store.Set(ops...); err != nil {
		return err
	}
	var added, updated []*v1.Operation
	for i, op := range ops {
		if isNew[i] {
			added = append(added, op)
		} else {
			updated = append(updated, op)
		}
	}
	if len(added) > 0 {
		o.notify(added, OPERATION_ADDED)
	}
	if len(updated) > 0 {
		o.notify(updated, OPERATION_UPDATED)
	}
	return nil
}

func (o *OpLog) Delete(opID ...int64) error {
	o.writeMu.Lock()
	defer o.writeMu.Unlock()

	removedOps, err := o.store.Delete(opID...)
	if err != nil {
		return err
	}

	o.notify(removedOps, OPERATION_DELETED)
	return nil
}

func (o *OpLog) Transform(q Query, f func(*v1.Operation) (*v1.Operation, error)) error {
	o.writeMu.Lock()
	defer o.writeMu.Unlock()

	var updated []*v1.Operation
	if err := o.store.Transform(q, func(op *v1.Operation) (*v1.Operation, error) {
		newOp, err := f(op)
		if err != nil || newOp == nil {
			return newOp, err
		}
		updated = append(updated, newOp)
		return newOp, nil
	}); err != nil {
		return err
	}

	if len(updated) > 0 {
		o.notify(updated, OPERATION_UPDATED)
	}
	return nil
}

type OpStore interface {
	// Query returns all operations that match the query.
	Query(q Query, f func(*v1.Operation) error) error
	// QueryMetadata is like Query, but only returns metadata about the operations.
	// this is useful for very high performance scans that don't deserialize the operation itself.
	QueryMetadata(q Query, f func(OpMetadata) error) error
	// Get returns the operation with the given ID.
	Get(opID int64) (*v1.Operation, error)
	// GetHighestOpIDAndModno returns the highest operation ID and modno in the store, used for synchronization.
	GetHighestOpIDAndModno(q Query) (int64, int64, error)
	// Add adds the given operations to the store.
	Add(op ...*v1.Operation) error
	// Update updates the given operations in the store.
	Update(op ...*v1.Operation) error
	// Set inserts or updates operations. Zero-valued fields (Id, Modno, FlowId) are
	// allocated automatically (like Add/Update), but non-zero values provided by the
	// caller are preserved. If Id is non-zero, it updates; if Id is zero, it inserts.
	Set(op ...*v1.Operation) error
	// Delete removes the operations with the given IDs from the store, and returns the removed operations.
	Delete(opID ...int64) ([]*v1.Operation, error)
	// Transform applies the given function to each operation that matches the query.
	Transform(q Query, f func(*v1.Operation) (*v1.Operation, error)) error
	// Version returns the current data version
	Version() (int64, error)
	// SetVersion sets the data version
	SetVersion(version int64) error
}

// OpMetadata is a struct that contains metadata about an operation without fetching the operation itself.
type OpMetadata struct {
	ID             int64
	FlowID         int64
	Modno          int64
	OriginalID     int64
	OriginalFlowID int64
	Status         v1.OperationStatus
	RepoID         string
	RepoGUID       string
	PlanID         string
	InstanceID     string
}
