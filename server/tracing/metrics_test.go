package tracing

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestRuntimeAndPoolMetrics(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	meter := provider.Meter("test")
	require.NoError(t, observeRuntime(meter))
	var snapshots int
	require.NoError(t, observePool(meter, func() sql.DBStats {
		snapshots++
		return sql.DBStats{MaxOpenConnections: 12, OpenConnections: 6, InUse: 2, WaitCount: 3, WaitDuration: 1500 * time.Millisecond}
	}))
	assert.Zero(t, snapshots)
	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &data))
	assert.Equal(t, 1, snapshots)
	values := map[string]float64{}
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch v := m.Data.(type) {
			case metricdata.Gauge[int64]:
				require.Len(t, v.DataPoints, 1)
				values[m.Name] = float64(v.DataPoints[0].Value)
			case metricdata.Sum[int64]:
				require.Len(t, v.DataPoints, 1)
				assert.True(t, v.IsMonotonic)
				values[m.Name] = float64(v.DataPoints[0].Value)
			case metricdata.Sum[float64]:
				require.Len(t, v.DataPoints, 1)
				assert.True(t, v.IsMonotonic)
				values[m.Name] = v.DataPoints[0].Value
			}
		}
	}
	assert.Positive(t, values["go.goroutine.count"])
	assert.Positive(t, values["go.memory.heap.objects"])
	assert.Contains(t, values, "go.gc.cycles")
	assert.Equal(t, 12.0, values["intentkit.db.connections.limit"])
	assert.Equal(t, 6.0, values["intentkit.db.connections.open"])
	assert.Equal(t, 2.0, values["intentkit.db.connections.in_use"])
	assert.Equal(t, 3.0, values["intentkit.db.wait.count"])
	assert.Equal(t, 1.5, values["intentkit.db.wait.duration"])
}
