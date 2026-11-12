package commands

import (
	"context"
	"whereiseveryone/internal/telemetry"
	"whereiseveryone/internal/users"
)

func (c *commandApp) mongoIndexes(ctx context.Context) {
	envHandler := c.mustGetEnvHandler()
	mongoCollections := c.mustGetMongoCollections(ctx, envHandler)

	usersAdapter := users.NewMongoAdapter(
		mongoCollections.Users, mongoCollections.PendingFriendRequests, c.timer, c.logger)

	if err := usersAdapter.EnsureIndexes(ctx); err != nil {
		c.logger.Fatalf("create indexes on users collection: %s", err.Error())
	}
	if err := telemetry.NewMongoStore(mongoCollections.Users.Database()).EnsureIndexes(ctx); err != nil {
		c.logger.Fatalf("create telemetry indexes: %s", err)
	}
}
