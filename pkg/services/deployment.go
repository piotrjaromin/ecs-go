package services

import (
	"errors"
	"time"

	awssdk "github.com/aws/aws-sdk-go/aws"
	ecssdk "github.com/aws/aws-sdk-go/service/ecs"

	"github.com/piotrjaromin/ecs-go/pkg/aws"
	"github.com/piotrjaromin/ecs-go/pkg/aws/codedeploy"
	"github.com/piotrjaromin/ecs-go/pkg/aws/ecr"
	"github.com/piotrjaromin/ecs-go/pkg/aws/ecs"

	"fmt"
	"strconv"
	"strings"
)

const (
	VariantBlue  = "blue"
	VariantGreen = "green"

	// TaskSetStatusPrimary is the status reported by ECS for the TaskSet that
	// is currently serving production traffic.
	TaskSetStatusPrimary = "PRIMARY"
)

// ErrNoLiveVariant is returned by GetLiveVariant when the service does not
// yet have a PRIMARY task set (e.g. it has never been deployed through
// CodeDeploy). Callers that need a "no variant yet" fallback (like Deploy)
// should check for this specific error with errors.Is instead of swallowing
// every error GetLiveVariant can return.
var ErrNoLiveVariant = errors.New("service has no live (PRIMARY) task set yet")

type Deployment interface {
	Deploy(clusterName, serviceName, image *string, imageIndex int, codedeployApp, codedeployGroup *string) (*DeployOutput, error)
	Scale(clusterName, serviceName *string, count uint) (*GenericOutput, error)
	ContinueDeployment(deploymentId *string) (*ContinueDeploymentOutput, error)
	ForceContinueDeployment(deploymentId *string) (*ContinueDeploymentOutput, error)
	RollbackDeployment(deploymentId *string) (*GenericOutput, error)
	ListDeployments(codedeployApp, codedeployGroup *string) (*ListDeploymentsOutput, error)
	RollbackLatestDeployment(codedeployApp, codedeployGroup *string) (*RollbackLatestOutput, error)
	ContinueLatestDeployment(codedeployApp, codedeployGroup *string) (*ContinueLatestOutput, error)
	ForceContinueLatestDeployment(codedeployApp, codedeployGroup *string) (*ContinueLatestOutput, error)
	WaitForState(deploymentId, state *string, waitTime int) (*WaitForStateOutput, error)
	WaitForLatest(codedeployApp, codedeployGroup, state *string, waitTime int) (*WaitForStateOutput, error)
	GetLiveVariant(clusterName, serviceName, codedeployApp, codedeployGroup *string) (*string, error)
	TagImage(repositoryName, currentTag, newTag *string) error
}

type DeploymentImpl struct {
	ecs        ecs.ECS
	ecr        ecr.ECR
	codedeploy codedeploy.CodeDeploy
}

func (d DeploymentImpl) ContinueDeployment(deploymentId *string) (*ContinueDeploymentOutput, error) {
	_, err := d.codedeploy.ContinueDeployment(deploymentId)
	if err != nil {
		return nil, err
	}

	return &ContinueDeploymentOutput{}, nil
}

func (d DeploymentImpl) ForceContinueDeployment(deploymentId *string) (*ContinueDeploymentOutput, error) {
	_, err := d.codedeploy.ForceContinueDeployment(deploymentId)
	if err != nil {
		return nil, err
	}

	return &ContinueDeploymentOutput{}, nil
}

func (d DeploymentImpl) RollbackDeployment(deploymentId *string) (*GenericOutput, error) {
	output, err := d.codedeploy.RollbackDeployment(deploymentId)
	if err != nil {
		return nil, err
	}

	return &GenericOutput{
		Status:        *output.Status,
		StatusMessage: *output.StatusMessage,
	}, nil
}

func (d DeploymentImpl) ListDeployments(codedeployApp, codedeployGroup *string) (*ListDeploymentsOutput, error) {
	deploymentIDs, err := d.codedeploy.ListDeployments(codedeployApp, codedeployGroup)
	if err != nil {
		return nil, err
	}

	ids := make([]string, 0)
	for _, id := range deploymentIDs {
		ids = append(ids, *id)
	}

	return &ListDeploymentsOutput{
		DeploymentIDs: ids,
	}, nil
}

func (d DeploymentImpl) Deploy(clusterName, serviceName, image *string, imageIndex int, codedeployApp, codedeployGroup *string) (*DeployOutput, error) {
	svc, err := d.ecs.GetService(clusterName, serviceName)
	if err != nil {
		return nil, err
	}

	if len(svc.LoadBalancers) == 0 {
		return nil, fmt.Errorf("Missing load balancers data in service")
	}

	taskDef, err := d.ecs.GetLatestTaskDefinition(svc.TaskDefinition)
	if err != nil {
		return nil, err
	}

	lb := svc.LoadBalancers[0]
	containerName := lb.ContainerName
	containerPort := strconv.FormatInt(*lb.ContainerPort, 10)

	nextVariant := awssdk.String(VariantGreen)
	currentVariant, err := d.GetLiveVariant(clusterName, serviceName, codedeployApp, codedeployGroup)
	if err != nil && !errors.Is(err, ErrNoLiveVariant) {
		// Any error other than "no live variant yet" (e.g. CodeDeploy API
		// errors, an active deployment in progress, malformed target group
		// data) is a real problem and must not be silently ignored.
		return nil, err
	}
	if currentVariant == nil || *currentVariant == VariantGreen {
		nextVariant = awssdk.String(VariantBlue)
	}

	updatedTaskDef, err := d.ecs.UpdateTaskDefinitions(taskDef, image, imageIndex, nextVariant)
	if err != nil {
		return nil, err
	}

	deployment, err := d.codedeploy.CreateDeployment(codedeployApp, codedeployGroup, updatedTaskDef.TaskDefinitionArn, containerName, &containerPort, svc.CapacityProviderStrategy)
	if err != nil {
		return nil, err
	}

	return &DeployOutput{
		DeploymentID:            *deployment,
		TaskDefinitionArn:       *updatedTaskDef.TaskDefinitionArn,
		SourceTaskDefinitionArn: fmt.Sprintf("%s:%d", *taskDef.Family, *taskDef.Revision),
	}, nil
}

func (d DeploymentImpl) Scale(clusterName, serviceName *string, count uint) (*GenericOutput, error) {
	svc, err := d.ecs.GetService(clusterName, serviceName)
	if err != nil {
		return nil, err
	}

	svc.SetDesiredCount(int64(count))

	_, err = d.ecs.UpdateService(svc)
	if err != nil {
		return nil, err
	}

	return &GenericOutput{
		Status:        "Accepted",
		StatusMessage: "Scaling instances started",
	}, nil
}

func getFamilyNameFromArn(taskDefArn string) string {
	familyWithRevision := strings.Split(taskDefArn, "/")[1]
	family := strings.Split(familyWithRevision, ":")[0]
	return family
}

func (d DeploymentImpl) RollbackLatestDeployment(codedeployApp, codedeployGroup *string) (*RollbackLatestOutput, error) {
	deploymentID, err := d.getLatestDeployment(codedeployApp, codedeployGroup)
	if err != nil {
		return nil, err
	}

	_, err = d.RollbackDeployment(deploymentID)
	if err != nil {
		return nil, err
	}

	return &RollbackLatestOutput{
		DeploymentID: *deploymentID,
	}, nil
}

func (d DeploymentImpl) ContinueLatestDeployment(codedeployApp, codedeployGroup *string) (*ContinueLatestOutput, error) {
	deploymentID, err := d.getLatestDeployment(codedeployApp, codedeployGroup)
	if err != nil {
		return nil, err
	}

	_, err = d.ContinueDeployment(deploymentID)
	if err != nil {
		return nil, err
	}

	return &ContinueLatestOutput{
		DeploymentID: *deploymentID,
	}, nil
}

func (d DeploymentImpl) ForceContinueLatestDeployment(codedeployApp, codedeployGroup *string) (*ContinueLatestOutput, error) {
	deploymentID, err := d.getLatestDeployment(codedeployApp, codedeployGroup)
	if err != nil {
		return nil, err
	}

	_, err = d.ForceContinueDeployment(deploymentID)
	if err != nil {
		return nil, err
	}

	return &ContinueLatestOutput{
		DeploymentID: *deploymentID,
	}, nil
}

func (d DeploymentImpl) WaitForState(deploymentId, state *string, waitTime int) (*WaitForStateOutput, error) {

	startTime := time.Now()

	err := d.codedeploy.WaitForSate(deploymentId, state, waitTime)
	if err != nil {
		return nil, err
	}

	timeTaken := time.Now().Sub(startTime)

	return &WaitForStateOutput{
		State:  *state,
		Waited: fmt.Sprintf("%f", timeTaken.Seconds()),
	}, nil
}

func (d DeploymentImpl) WaitForLatest(codedeployApp, codedeployGroup, state *string, waitTime int) (*WaitForStateOutput, error) {

	startTime := time.Now()
	deploymentID, err := d.getLatestDeployment(codedeployApp, codedeployGroup)
	if err != nil {
		return nil, err
	}

	err = d.codedeploy.WaitForSate(deploymentID, state, waitTime)
	if err != nil {
		return nil, err
	}

	timeTaken := time.Now().Sub(startTime)

	return &WaitForStateOutput{
		State:  *state,
		Waited: fmt.Sprintf("%f", timeTaken.Seconds()),
	}, nil
}

func (d DeploymentImpl) getLatestDeployment(codedeployApp, codedeployGroup *string) (*string, error) {
	deployments, err := d.ListDeployments(codedeployApp, codedeployGroup)
	if err != nil {
		return nil, err
	}

	if len(deployments.DeploymentIDs) == 0 {
		return nil, fmt.Errorf("No running deployments found")
	}

	deploymentID := deployments.DeploymentIDs[0]

	return &deploymentID, nil
}

func (d DeploymentImpl) GetLiveVariant(clusterName, serviceName, codedeployApp, codedeployGroup *string) (*string, error) {
	// Ask CodeDeploy directly whether a deployment is actively in-flight.
	// This is the authoritative source for "is a deployment in progress" -
	// ECS TaskSets are a side-effect that can linger (e.g. an old TaskSet
	// still DRAINING) well after CodeDeploy has already reached a terminal
	// state (Succeeded/Failed/Stopped), so they must not be used to decide
	// this.
	activeDeployments, err := d.codedeploy.ListDeployments(codedeployApp, codedeployGroup)
	if err != nil {
		return nil, err
	}
	if len(activeDeployments) > 0 {
		return nil, fmt.Errorf("Service is during deployment")
	}

	svc, err := d.ecs.GetService(clusterName, serviceName)
	if err != nil {
		return nil, err
	}

	if len(svc.TaskSets) == 0 {
		return nil, ErrNoLiveVariant
	}

	var primary *ecssdk.TaskSet
	for _, ts := range svc.TaskSets {
		if ts.Status != nil && *ts.Status == TaskSetStatusPrimary {
			primary = ts
			break
		}
	}

	if primary == nil {
		return nil, ErrNoLiveVariant
	}

	if len(primary.LoadBalancers) == 0 {
		return nil, fmt.Errorf("Missing load balancers data in primary task set")
	}

	tgArn := *primary.LoadBalancers[0].TargetGroupArn
	if strings.Contains(tgArn, VariantBlue) {
		return awssdk.String(VariantBlue), nil
	}
	if strings.Contains(tgArn, VariantGreen) {
		return awssdk.String(VariantGreen), nil
	}
	return nil, fmt.Errorf("Cannot find variant name in target group ARN: %s", tgArn)
}

func (d DeploymentImpl) TagImage(repositoryName, currentTag, newTag *string) error {
	return d.ecr.TagImage(repositoryName, currentTag, newTag)
}

func NewDeployment() (Deployment, error) {
	sess, err := aws.GetSession()
	if err != nil {
		return nil, err
	}

	ecsSvc := ecs.NewEcs(sess)
	codedeploySvc := codedeploy.NewCodeDeploy(sess)
	ecrSvc := ecr.NewEcr(sess)
	return &DeploymentImpl{
		ecs:        ecsSvc,
		codedeploy: codedeploySvc,
		ecr:        ecrSvc,
	}, nil
}
