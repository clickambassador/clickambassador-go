package clickambassador

import (
	"context"
	"net/url"
	"strconv"
)

// Iter walks every item of a paginated list, fetching the next page when the current one is used up.
//
//	it := client.Campaigns.ListAll(ctx, nil)
//	for it.Next() {
//		fmt.Println(it.Value().Name)
//	}
//	if err := it.Err(); err != nil { ... }
//
// With Go 1.23 or later, range over it.All() instead.
type Iter[T any] struct {
	fetch func() ([]T, bool, error)
	page  []T
	cur   T
	more  bool
	err   error
}

// page is every pagination shape the API answers with: limit/offset with a total, limit/offset or
// page/pageSize with hasMore, or limit/offset alone.
type pageInfo struct {
	Limit   *int  `json:"limit"`
	Offset  *int  `json:"offset"`
	Total   *int  `json:"total"`
	HasMore *bool `json:"hasMore"`
}

func newIter[T any](ctx context.Context, t *transport, id string, pathArgs []string, query url.Values, advance string, opts []RequestOption) *Iter[T] {
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	pos, _ := strconv.Atoi(q.Get(advance)) // "offset" counts items from 0, "page" counts pages from 1
	if advance == "page" && pos == 0 {
		pos = 1
	}
	return &Iter[T]{more: true, fetch: func() ([]T, bool, error) {
		if pos > 0 {
			q.Set(advance, strconv.Itoa(pos))
		}
		var out struct {
			Data       []T      `json:"data"`
			Pagination pageInfo `json:"pagination"`
		}
		if err := t.do(ctx, id, pathArgs, q, nil, &out, opts); err != nil {
			return nil, false, err
		}
		n, p := len(out.Data), out.Pagination
		if advance == "page" {
			pos++
		} else {
			pos += n
		}
		more := n > 0
		switch {
		case p.HasMore != nil:
			more = more && *p.HasMore
		case p.Total != nil && p.Offset != nil:
			more = more && *p.Offset+n < *p.Total
		case p.Limit != nil:
			more = more && n >= *p.Limit
		}
		return out.Data, more, nil
	}}
}

// Next advances to the next item. It returns false at the end of the list or on an error; check Err.
func (it *Iter[T]) Next() bool {
	for len(it.page) == 0 {
		if !it.more || it.err != nil {
			return false
		}
		it.page, it.more, it.err = it.fetch()
		if it.err != nil {
			return false
		}
	}
	it.cur, it.page = it.page[0], it.page[1:]
	return true
}

// Value is the item Next advanced to.
func (it *Iter[T]) Value() T { return it.cur }

// Err is the error that stopped the iteration, if any.
func (it *Iter[T]) Err() error { return it.err }

// All returns the iteration as a range-over-func sequence (Go 1.23+):
//
//	for campaign, err := range client.Campaigns.ListAll(ctx, nil).All() { ... }
//
// An error is yielded once, as the last pair.
func (it *Iter[T]) All() func(yield func(T, error) bool) {
	return func(yield func(T, error) bool) {
		for it.Next() {
			if !yield(it.cur, nil) {
				return
			}
		}
		if it.err != nil {
			var zero T
			yield(zero, it.err)
		}
	}
}

// Collect reads the rest of the list into a slice.
func (it *Iter[T]) Collect() ([]T, error) {
	var all []T
	for it.Next() {
		all = append(all, it.cur)
	}
	return all, it.err
}
