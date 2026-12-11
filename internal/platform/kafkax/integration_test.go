//go:build integration

package kafkax

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	redpandacontainer "github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

func TestKafkaIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	container, err := redpandacontainer.Run(ctx,
		"docker.redpanda.com/redpandadata/redpanda:v24.2.7",
		redpandacontainer.WithAutoCreateTopics(),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })

	broker, err := container.KafkaSeedBroker(ctx)
	require.NoError(t, err)

	const topic = "kafkax-test"
	cl, err := NewClient([]string{broker},
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtEnd()),
	)
	require.NoError(t, err)
	defer cl.Close()

	adm := kadm.NewClient(cl)
	_, err = adm.CreateTopics(ctx, 12, 1, nil, topic)
	require.NoError(t, err)

	recs := make([]*kgo.Record, 0, 100)
	for i := 0; i < 100; i++ {
		recs = append(recs, &kgo.Record{
			Topic: topic, Key: []byte(fmt.Sprintf("driver:%d", i)),
			Value: []byte(fmt.Sprintf("position-%d", i)),
		})
	}
	require.NoError(t, SyncProduce(ctx, cl, recs...))
	require.NoError(t, Ping(ctx, cl))

	seen := make(map[string]bool, 100)
	for len(seen) < 100 {
		fetches := cl.PollRecords(ctx, 100)
		require.NoError(t, fetches.Err())
		fetches.EachRecord(func(r *kgo.Record) {
			seen[string(r.Value)] = true
		})
	}
	for i := 0; i < 100; i++ {
		assert.True(t, seen[fmt.Sprintf("position-%d", i)], "record %d missing", i)
	}
}
