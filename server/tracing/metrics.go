package tracing

import (
	"context"
	"database/sql"
	"runtime"
	"runtime/metrics"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
)

func observeRuntime(m metric.Meter) error {
	goroutines, err := m.Int64ObservableGauge("go.goroutine.count", metric.WithUnit("{goroutine}"))
	if err != nil {
		return err
	}
	heap, err := m.Int64ObservableGauge("go.memory.heap.objects", metric.WithUnit("By"))
	if err != nil {
		return err
	}
	cycles, err := m.Int64ObservableCounter("go.gc.cycles", metric.WithUnit("{cycle}"))
	if err != nil {
		return err
	}
	_, err = m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		// Sample runtime counters only when the exporter collects a batch.
		samples := []metrics.Sample{
			{Name: "/memory/classes/heap/objects:bytes"},
			{Name: "/gc/cycles/total:gc-cycles"},
		}
		metrics.Read(samples)
		o.ObserveInt64(goroutines, int64(runtime.NumGoroutine()))
		o.ObserveInt64(heap, int64(samples[0].Value.Uint64()))
		o.ObserveInt64(cycles, int64(samples[1].Value.Uint64()))
		return nil
	}, goroutines, heap, cycles)
	return err
}

// ObserveDB reports pool pressure from database/sql without issuing queries.
func ObserveDB(db *sql.DB) error {
	if !Enabled() {
		return nil
	}
	return observePool(otel.Meter("intentkit"), db.Stats)
}

func observePool(m metric.Meter, stats func() sql.DBStats) error {
	open, err := m.Int64ObservableGauge("intentkit.db.connections.open", metric.WithUnit("{connection}"))
	if err != nil {
		return err
	}
	used, err := m.Int64ObservableGauge("intentkit.db.connections.in_use", metric.WithUnit("{connection}"))
	if err != nil {
		return err
	}
	limit, err := m.Int64ObservableGauge("intentkit.db.connections.limit", metric.WithUnit("{connection}"))
	if err != nil {
		return err
	}
	waits, err := m.Int64ObservableCounter("intentkit.db.wait.count", metric.WithUnit("{wait}"))
	if err != nil {
		return err
	}
	duration, err := m.Float64ObservableCounter("intentkit.db.wait.duration", metric.WithUnit("s"))
	if err != nil {
		return err
	}
	_, err = m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		s := stats()
		o.ObserveInt64(open, int64(s.OpenConnections))
		o.ObserveInt64(used, int64(s.InUse))
		o.ObserveInt64(limit, int64(s.MaxOpenConnections))
		o.ObserveInt64(waits, s.WaitCount)
		o.ObserveFloat64(duration, s.WaitDuration.Seconds())
		return nil
	}, open, used, limit, waits, duration)
	return err
}
