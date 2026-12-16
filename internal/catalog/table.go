package catalog

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// CreateCatalog creates a new on-demand table and waits for it to become usable.
// Existing tables are never adopted by this operation.
func (c *AWSCloud) CreateCatalog(ctx context.Context) error {
	callCtx, cancel := context.WithTimeout(ctx, metadataTimeout)
	_, err := c.ddb.CreateTable(callCtx, &dynamodb.CreateTableInput{
		TableName: aws.String(c.table), BillingMode: dt.BillingModePayPerRequest,
		AttributeDefinitions: []dt.AttributeDefinition{{AttributeName: aws.String("PK"), AttributeType: dt.ScalarAttributeTypeS}, {AttributeName: aws.String("SK"), AttributeType: dt.ScalarAttributeTypeS}},
		KeySchema:            []dt.KeySchemaElement{{AttributeName: aws.String("PK"), KeyType: dt.KeyTypeHash}, {AttributeName: aws.String("SK"), KeyType: dt.KeyTypeRange}},
	}, func(o *dynamodb.Options) { o.Retryer = aws.NopRetryer{} })
	cancel()
	if err != nil {
		return fmt.Errorf("table %s creation was not confirmed; inspect AWS and use the existing-table option if it exists: %w", c.table, err)
	}
	if err = dynamodb.NewTableExistsWaiter(c.ddb).Wait(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(c.table)}, 5*time.Minute); err != nil {
		return fmt.Errorf("table %s was created but is not ready; inspect AWS and retry with the existing-table option: %w", c.table, err)
	}
	return nil
}
