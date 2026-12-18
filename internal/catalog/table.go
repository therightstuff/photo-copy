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
	input := &dynamodb.CreateTableInput{
		TableName: aws.String(c.table), BillingMode: dt.BillingModePayPerRequest,
		AttributeDefinitions: []dt.AttributeDefinition{{AttributeName: aws.String("PK"), AttributeType: dt.ScalarAttributeTypeS}, {AttributeName: aws.String("SK"), AttributeType: dt.ScalarAttributeTypeS}},
		KeySchema:            []dt.KeySchemaElement{{AttributeName: aws.String("PK"), KeyType: dt.KeyTypeHash}, {AttributeName: aws.String("SK"), KeyType: dt.KeyTypeRange}},
	}
	if c.version == 2 {
		input.DeletionProtectionEnabled = aws.Bool(true)
		for _, name := range []string{"browsePK", "browseSK"} {
			input.AttributeDefinitions = append(input.AttributeDefinitions, dt.AttributeDefinition{AttributeName: aws.String(name), AttributeType: dt.ScalarAttributeTypeS})
		}
		input.GlobalSecondaryIndexes = []dt.GlobalSecondaryIndex{{IndexName: aws.String("Browse"), KeySchema: []dt.KeySchemaElement{{AttributeName: aws.String("browsePK"), KeyType: dt.KeyTypeHash}, {AttributeName: aws.String("browseSK"), KeyType: dt.KeyTypeRange}}, Projection: &dt.Projection{ProjectionType: dt.ProjectionTypeKeysOnly}}}
	}
	_, err := c.ddb.CreateTable(callCtx, input, func(o *dynamodb.Options) { o.Retryer = aws.NopRetryer{} })
	cancel()
	if err != nil {
		return fmt.Errorf("table %s creation was not confirmed; inspect AWS and use the existing-table option if it exists: %w", c.table, err)
	}
	if err = dynamodb.NewTableExistsWaiter(c.ddb).Wait(ctx, &dynamodb.DescribeTableInput{TableName: aws.String(c.table)}, 5*time.Minute); err != nil {
		return fmt.Errorf("table %s was created but is not ready; inspect AWS and retry with the existing-table option: %w", c.table, err)
	}
	if c.version == 2 {
		control := c.record("CONTROL")
		control["catalogId"] = strAttr(revision())
		control["generation"] = numAttr(1)
		control["sequence"] = numAttr(0)
		control["schemaVersion"] = numAttr(2)
		control["state"] = strAttr("ready")
		_, err = c.ddb.PutItem(ctx, &dynamodb.PutItemInput{TableName: aws.String(c.table), Item: control, ConditionExpression: aws.String("attribute_not_exists(PK)")})
		if err != nil {
			return fmt.Errorf("created table %s but could not confirm v2 CONTROL initialization: %w", c.table, err)
		}
	}
	return nil
}
