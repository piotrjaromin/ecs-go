package services

import (
	"errors"
	"testing"

	awssdk "github.com/aws/aws-sdk-go/aws"
	ecssdk "github.com/aws/aws-sdk-go/service/ecs"

	"github.com/piotrjaromin/ecs-go/pkg/aws/codedeploy"
	"github.com/piotrjaromin/ecs-go/pkg/aws/ecs"

	"github.com/stretchr/testify/assert"
)

var testClusterName = "cluster"
var testServiceName = "service"
var testCodedeployApp = "codedeployApp"
var testCodedeployGroup = "codedeployGroup"

// mockedECS implements ecs.ECS. Only GetService is exercised by
// GetLiveVariant/Deploy in these tests.
type mockedECS struct {
	ecs.ECS
	Service             *ecssdk.Service
	GetServiceErr       error
	LatestTaskDef       *ecssdk.TaskDefinition
	GetLatestTaskDefErr error
	UpdatedTaskDef      *ecssdk.TaskDefinition
}

func (m mockedECS) GetService(clusterName, serviceName *string) (*ecssdk.Service, error) {
	if m.GetServiceErr != nil {
		return nil, m.GetServiceErr
	}
	return m.Service, nil
}

func (m mockedECS) GetLatestTaskDefinition(taskDefArn *string) (*ecssdk.TaskDefinition, error) {
	if m.GetLatestTaskDefErr != nil {
		return nil, m.GetLatestTaskDefErr
	}
	return m.LatestTaskDef, nil
}

func (m mockedECS) UpdateTaskDefinitions(taskDef *ecssdk.TaskDefinition, image *string, imageIndex int, variant *string) (*ecssdk.TaskDefinition, error) {
	return m.UpdatedTaskDef, nil
}

// mockedCodeDeploy implements codedeploy.CodeDeploy. Only ListDeployments and
// CreateDeployment are exercised in these tests.
type mockedCodeDeploy struct {
	codedeploy.CodeDeploy
	ActiveDeploymentIDs []*string
	ListDeploymentsErr  error
	CreatedDeploymentID *string
}

func (m mockedCodeDeploy) ListDeployments(codedeployApp, codedeployGroup *string) ([]*string, error) {
	if m.ListDeploymentsErr != nil {
		return nil, m.ListDeploymentsErr
	}
	return m.ActiveDeploymentIDs, nil
}

func (m mockedCodeDeploy) CreateDeployment(codedeployApp, codedeployGroup, taskDefinitionArn, containerName, containerPort *string, capacityProviderStrategy []*ecssdk.CapacityProviderStrategyItem) (*string, error) {
	return m.CreatedDeploymentID, nil
}

func primaryTaskSet(variantTargetGroupArn string) *ecssdk.TaskSet {
	return &ecssdk.TaskSet{
		Status: awssdk.String(TaskSetStatusPrimary),
		LoadBalancers: []*ecssdk.LoadBalancer{
			{TargetGroupArn: awssdk.String(variantTargetGroupArn)},
		},
	}
}

func drainingTaskSet(variantTargetGroupArn string) *ecssdk.TaskSet {
	return &ecssdk.TaskSet{
		Status: awssdk.String("DRAINING"),
		LoadBalancers: []*ecssdk.LoadBalancer{
			{TargetGroupArn: awssdk.String(variantTargetGroupArn)},
		},
	}
}

func newDeploymentImpl(ecsMock mockedECS, codedeployMock mockedCodeDeploy) DeploymentImpl {
	return DeploymentImpl{
		ecs:        ecsMock,
		codedeploy: codedeployMock,
	}
}

func TestGetLiveVariant_ReturnsErrorWhenDeploymentIsActiveInCodeDeploy(t *testing.T) {
	// CodeDeploy says a deployment is still running (InProgress/Ready/etc),
	// regardless of what ECS TaskSets look like.
	deploymentID := "deployment-1"
	d := newDeploymentImpl(
		mockedECS{
			Service: &ecssdk.Service{
				TaskSets: []*ecssdk.TaskSet{primaryTaskSet("arn:target-group/blue")},
			},
		},
		mockedCodeDeploy{ActiveDeploymentIDs: []*string{&deploymentID}},
	)

	variant, err := d.GetLiveVariant(&testClusterName, &testServiceName, &testCodedeployApp, &testCodedeployGroup)

	assert.Nil(t, variant)
	assert.EqualError(t, err, "Service is during deployment")
}

func TestGetLiveVariant_SucceedsWhenCodeDeployIsTerminalEvenWithStaleDrainingTaskSet(t *testing.T) {
	// Regression test: CodeDeploy has already reached a terminal state
	// (Stopped/Succeeded/Failed -> no active deployments returned), but ECS
	// still has a stale DRAINING task set lingering alongside the PRIMARY
	// one. This must NOT be reported as "during deployment".
	d := newDeploymentImpl(
		mockedECS{
			Service: &ecssdk.Service{
				TaskSets: []*ecssdk.TaskSet{
					drainingTaskSet("arn:target-group/green"),
					primaryTaskSet("arn:target-group/blue"),
				},
			},
		},
		mockedCodeDeploy{ActiveDeploymentIDs: []*string{}},
	)

	variant, err := d.GetLiveVariant(&testClusterName, &testServiceName, &testCodedeployApp, &testCodedeployGroup)

	assert.Nil(t, err, "Error should not exist")
	assert.Equal(t, VariantBlue, *variant)
}

func TestGetLiveVariant_ReturnsErrNoLiveVariantWhenNoTaskSets(t *testing.T) {
	d := newDeploymentImpl(
		mockedECS{
			Service: &ecssdk.Service{TaskSets: []*ecssdk.TaskSet{}},
		},
		mockedCodeDeploy{ActiveDeploymentIDs: []*string{}},
	)

	variant, err := d.GetLiveVariant(&testClusterName, &testServiceName, &testCodedeployApp, &testCodedeployGroup)

	assert.Nil(t, variant)
	assert.True(t, errors.Is(err, ErrNoLiveVariant))
}

func TestGetLiveVariant_ReturnsErrNoLiveVariantWhenNoPrimaryTaskSet(t *testing.T) {
	d := newDeploymentImpl(
		mockedECS{
			Service: &ecssdk.Service{
				TaskSets: []*ecssdk.TaskSet{drainingTaskSet("arn:target-group/blue")},
			},
		},
		mockedCodeDeploy{ActiveDeploymentIDs: []*string{}},
	)

	variant, err := d.GetLiveVariant(&testClusterName, &testServiceName, &testCodedeployApp, &testCodedeployGroup)

	assert.Nil(t, variant)
	assert.True(t, errors.Is(err, ErrNoLiveVariant))
}

func TestGetLiveVariant_PropagatesCodeDeployError(t *testing.T) {
	d := newDeploymentImpl(
		mockedECS{},
		mockedCodeDeploy{ListDeploymentsErr: errors.New("boom")},
	)

	variant, err := d.GetLiveVariant(&testClusterName, &testServiceName, &testCodedeployApp, &testCodedeployGroup)

	assert.Nil(t, variant)
	assert.EqualError(t, err, "boom")
}

func TestGetLiveVariant_ErrorsWhenPrimaryTaskSetHasNoLoadBalancer(t *testing.T) {
	d := newDeploymentImpl(
		mockedECS{
			Service: &ecssdk.Service{
				TaskSets: []*ecssdk.TaskSet{{Status: awssdk.String(TaskSetStatusPrimary)}},
			},
		},
		mockedCodeDeploy{ActiveDeploymentIDs: []*string{}},
	)

	variant, err := d.GetLiveVariant(&testClusterName, &testServiceName, &testCodedeployApp, &testCodedeployGroup)

	assert.Nil(t, variant)
	assert.EqualError(t, err, "Missing load balancers data in primary task set")
}

func TestDeploy_DefaultsToBlueOnFirstDeploymentWithNoLiveVariant(t *testing.T) {
	// First ever deployment: service has no TaskSets yet (GetLiveVariant
	// returns ErrNoLiveVariant), Deploy must treat that as "no current
	// variant" and proceed, defaulting to blue, instead of failing.
	image := "repo/image:tag"
	d := newDeploymentImpl(
		mockedECS{
			Service: &ecssdk.Service{
				TaskDefinition: awssdk.String("arn:task-def/family:1"),
				LoadBalancers: []*ecssdk.LoadBalancer{
					{ContainerName: awssdk.String("app"), ContainerPort: awssdk.Int64(8080)},
				},
				TaskSets: []*ecssdk.TaskSet{},
			},
			LatestTaskDef: &ecssdk.TaskDefinition{
				Family:   awssdk.String("family"),
				Revision: awssdk.Int64(1),
			},
			UpdatedTaskDef: &ecssdk.TaskDefinition{
				TaskDefinitionArn: awssdk.String("arn:task-def/family:2"),
			},
		},
		mockedCodeDeploy{
			ActiveDeploymentIDs: []*string{},
			CreatedDeploymentID: awssdk.String("new-deployment-id"),
		},
	)

	output, err := d.Deploy(&testClusterName, &testServiceName, &image, 0, &testCodedeployApp, &testCodedeployGroup)

	assert.Nil(t, err, "Error should not exist")
	assert.Equal(t, "new-deployment-id", output.DeploymentID)
}

func TestDeploy_PropagatesUnexpectedErrorFromGetLiveVariant(t *testing.T) {
	// CodeDeploy reports an active deployment: Deploy must NOT silently
	// swallow this and proceed to create a conflicting deployment.
	image := "repo/image:tag"
	activeDeploymentID := "already-running"
	d := newDeploymentImpl(
		mockedECS{
			Service: &ecssdk.Service{
				TaskDefinition: awssdk.String("arn:task-def/family:1"),
				LoadBalancers: []*ecssdk.LoadBalancer{
					{ContainerName: awssdk.String("app"), ContainerPort: awssdk.Int64(8080)},
				},
				TaskSets: []*ecssdk.TaskSet{primaryTaskSet("arn:target-group/blue")},
			},
			LatestTaskDef: &ecssdk.TaskDefinition{
				Family:   awssdk.String("family"),
				Revision: awssdk.Int64(1),
			},
		},
		mockedCodeDeploy{
			ActiveDeploymentIDs: []*string{&activeDeploymentID},
			CreatedDeploymentID: awssdk.String("should-not-be-used"),
		},
	)

	output, err := d.Deploy(&testClusterName, &testServiceName, &image, 0, &testCodedeployApp, &testCodedeployGroup)

	assert.Nil(t, output)
	assert.EqualError(t, err, "Service is during deployment")
}
