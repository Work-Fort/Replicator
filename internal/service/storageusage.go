package service

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Kinds of the storage usage's buckets.
const (
	// BucketPrinter is the files of one printer, by its ID.
	BucketPrinter = "printer"
	// BucketUnassigned is the files that belong to no printer. There is one,
	// with the ID UnassignedFiles.
	BucketUnassigned = "unassigned"
)

// StorageUsage is what Replicator stores, as one caller may see it, and a
// page of its buckets.
type StorageUsage struct {
	AsOf time.Time
	// Totals is nil when the caller may not read them.
	Totals *StorageTotals
	// VisibleBytes are those of every bucket the caller may read.
	VisibleBytes int64
	Buckets      []StorageBucket
	NextToken    string
}

// StorageTotals are of all files, whoever asks. How much is in backups is not
// known here.
type StorageTotals struct {
	LiveBytes int64
	// ReclaimableBytes: nothing holds an artifact, so all could be deleted.
	ReclaimableBytes int64
	// PendingBytes are of deleted files that are still on the disk.
	PendingBytes int64
}

// StorageBucket is the files of one printer, or those of none.
type StorageBucket struct {
	Kind, ID, Name string
	Bytes          int64
	// ReclaimableBytes is nil when the caller may not learn it.
	ReclaimableBytes *int64
}

// StorageUsageQuery picks the buckets of an answer.
type StorageUsageQuery struct {
	BucketKind string // "" for every kind
	PageSize   int    // 0 for the default; a larger one than MaxPageSize is cut
	PageToken  string
}

// Usage returns how much is stored. The totals do not depend on c and need a
// permission of their own; everything else is made only from the buckets c may
// read, which are picked first. It fails with domain.ErrBadPage.
func (s *ArtifactService) Usage(ctx context.Context, c domain.Caller, q StorageUsageQuery) (*StorageUsage, error) {
	size, err := pageSize(min(q.PageSize, MaxPageSize))
	if err != nil {
		return nil, err
	}
	var after *StorageBucket
	if q.PageToken != "" {
		cursor, ok := s.usage.open(c, q.PageToken)
		f := strings.Split(cursor, "\n")
		if !ok || len(f) != 4 || f[0] != strconv.Quote(q.BucketKind) {
			return nil, domain.ErrBadPage
		}
		n, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			return nil, domain.ErrBadPage
		}
		after = &StorageBucket{Bytes: n, Kind: f[2], ID: f[3]}
	}
	// Decided from the permissions alone.
	auth := s.cfg.Auth
	read, clean := auth.ArtifactReadScope(ctx, c), auth.ArtifactDeleteScope(ctx, c)
	impact, totals := auth.MaySeeCleanupImpact(ctx, c), auth.MayReadStorageTotals(ctx, c)

	asOf := s.cfg.Now().UTC()
	u, err := s.cfg.Store.ArtifactUsage(ctx)
	if err != nil {
		return nil, err
	}
	out := &StorageUsage{AsOf: asOf}
	if totals {
		out.Totals = &StorageTotals{PendingBytes: u.RetiredBytes}
	}
	var buckets []StorageBucket
	for _, p := range u.Printers {
		if totals {
			out.Totals.LiveBytes += p.Bytes
			out.Totals.ReclaimableBytes += p.Bytes
		}
		if !read.Covers(p.PrinterID) {
			continue
		}
		out.VisibleBytes += p.Bytes
		b := StorageBucket{Kind: BucketPrinter, ID: p.PrinterID, Name: p.DisplayName, Bytes: p.Bytes}
		if p.PrinterID == "" {
			b.Kind, b.ID = BucketUnassigned, UnassignedFiles
		}
		if impact && clean.Covers(p.PrinterID) {
			b.ReclaimableBytes = &p.Bytes
		}
		if (q.BucketKind == "" || q.BucketKind == b.Kind) && (after == nil || compareBuckets(b, *after) > 0) {
			buckets = append(buckets, b)
		}
	}
	slices.SortFunc(buckets, compareBuckets)
	if len(buckets) > size {
		buckets = buckets[:size]
		last := buckets[size-1]
		out.NextToken = s.usage.seal(c, strings.Join([]string{strconv.Quote(q.BucketKind), strconv.FormatInt(last.Bytes, 10), last.Kind, last.ID}, "\n"))
	}
	out.Buckets = buckets
	return out, nil
}

// compareBuckets puts the largest first, then goes by kind and ID.
func compareBuckets(a, b StorageBucket) int {
	return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
}
