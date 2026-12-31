package aws

import (
	"context"
	"errors"
	"os/exec"
	"sort"
	"sync"
	"time"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/codepipeline"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
)

// Scope to profil i region, w których wykonywane jest zapytanie.
type Scope struct{ Profile, Region string }

type Clients struct {
	mu    sync.Mutex
	cache map[Scope]sdk.Config
}

func New() *Clients { return &Clients{cache: map[Scope]sdk.Config{}} }

// config trzyma konfigurację w pamięci, żeby nie pobierać poświadczeń roli przy każdym odświeżeniu.
func (c *Clients) config(ctx context.Context, s Scope) (sdk.Config, error) {
	if s.Region == "" {
		return sdk.Config{}, errors.New("profil nie ma domyślnego regionu, podaj region")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cfg, ok := c.cache[s]; ok {
		return cfg, nil
	}
	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithSharedConfigProfile(s.Profile), config.WithRegion(s.Region))
	if err == nil {
		c.cache[s] = cfg
	}
	return cfg, err
}

// Login uruchamia logowanie przez AWS CLI, które samo otwiera przeglądarkę.
func (c *Clients) Login(ctx context.Context, p Profile) error {
	var args []string
	switch p.Login {
	case LoginSSO:
		args = []string{"sso", "login", "--profile", p.Name}
	case LoginConsole:
		args = []string{"login", "--profile", p.Name}
	default:
		return errors.New("ten profil nie korzysta z logowania przez przeglądarkę")
	}
	out, err := exec.CommandContext(ctx, "aws", args...).CombinedOutput()
	if ctx.Err() != nil {
		return errors.New("logowanie przerwane lub przekroczono czas")
	}
	if err != nil {
		if len(out) > 0 {
			return errors.New(string(out))
		}
		return err
	}
	c.mu.Lock()
	clear(c.cache)
	c.mu.Unlock()
	return nil
}

type Instance struct {
	ID, Name, Platform, IP, Ping string
	Online                       bool
}

// Instances zwraca maszyny zarządzane przez SSM. warning jest ustawiony, gdy
// brakuje nazw z EC2, bo sama lista SSM nadal jest użyteczna.
func (c *Clients) Instances(ctx context.Context, s Scope) (list []Instance, warning string, err error) {
	cfg, err := c.config(ctx, s)
	if err != nil {
		return nil, "", err
	}
	pages := ssm.NewDescribeInstanceInformationPaginator(ssm.NewFromConfig(cfg), &ssm.DescribeInstanceInformationInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, "", err
		}
		for _, i := range page.InstanceInformationList {
			list = append(list, Instance{
				ID: sdk.ToString(i.InstanceId), Name: sdk.ToString(i.Name),
				Platform: sdk.ToString(i.PlatformName) + " " + sdk.ToString(i.PlatformVersion),
				IP:       sdk.ToString(i.IPAddress), Ping: string(i.PingStatus), Online: i.PingStatus == "Online",
			})
		}
	}
	if len(list) > 0 {
		names, err := ec2Names(ctx, cfg)
		if err != nil {
			warning = "Nie udało się pobrać nazw z EC2: " + err.Error()
		}
		for i := range list {
			if n := names[list[i].ID]; n != "" {
				list[i].Name = n
			}
		}
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Online != b.Online {
			return a.Online
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ID < b.ID
	})
	return list, warning, nil
}

func ec2Names(ctx context.Context, cfg sdk.Config) (map[string]string, error) {
	names := map[string]string{}
	pages := ec2.NewDescribeInstancesPaginator(ec2.NewFromConfig(cfg), &ec2.DescribeInstancesInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return names, err
		}
		for _, r := range page.Reservations {
			for _, i := range r.Instances {
				for _, t := range i.Tags {
					if sdk.ToString(t.Key) == "Name" {
						names[sdk.ToString(i.InstanceId)] = sdk.ToString(t.Value)
					}
				}
			}
		}
	}
	return names, nil
}

// TerminateSession zamyka sesję po stronie AWS; bez tego wisi do limitu bezczynności.
func (c *Clients) TerminateSession(ctx context.Context, profile, region, id string) error {
	cfg, err := c.config(ctx, Scope{profile, region})
	if err != nil {
		return err
	}
	_, err = ssm.NewFromConfig(cfg).TerminateSession(ctx, &ssm.TerminateSessionInput{SessionId: &id})
	return err
}

type Pipeline struct {
	Name, Status string
	Started      *time.Time
	Err          string
}

// Pipelines zwraca pipeline'y ze stanem ostatniego uruchomienia.
func (c *Clients) Pipelines(ctx context.Context, s Scope) ([]Pipeline, error) {
	cfg, err := c.config(ctx, s)
	if err != nil {
		return nil, err
	}
	client := codepipeline.NewFromConfig(cfg)
	var list []Pipeline
	pages := codepipeline.NewListPipelinesPaginator(client, &codepipeline.ListPipelinesInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range page.Pipelines {
			list = append(list, Pipeline{Name: sdk.ToString(p.Name)})
		}
	}
	// Limit równoległości, żeby nie wpaść w throttling API.
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i := range list {
		wg.Add(1)
		go func(p *Pipeline) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			out, err := client.ListPipelineExecutions(ctx, &codepipeline.ListPipelineExecutionsInput{
				PipelineName: &p.Name, MaxResults: sdk.Int32(1)})
			if err != nil {
				p.Err = err.Error()
			} else if len(out.PipelineExecutionSummaries) > 0 {
				e := out.PipelineExecutionSummaries[0]
				p.Status, p.Started = string(e.Status), e.StartTime
			}
		}(&list[i])
	}
	wg.Wait()
	return list, nil
}

type Stage struct {
	Name, Status string
	Actions      []Action
}

type Action struct {
	Name, Status, Summary, Error, URL string
	Changed                           *time.Time
}

func (c *Clients) Pipeline(ctx context.Context, s Scope, name string) ([]Stage, error) {
	cfg, err := c.config(ctx, s)
	if err != nil {
		return nil, err
	}
	out, err := codepipeline.NewFromConfig(cfg).GetPipelineState(ctx, &codepipeline.GetPipelineStateInput{Name: &name})
	if err != nil {
		return nil, err
	}
	var stages []Stage
	for _, st := range out.StageStates {
		stage := Stage{Name: sdk.ToString(st.StageName)}
		if st.LatestExecution != nil {
			stage.Status = string(st.LatestExecution.Status)
		}
		for _, a := range st.ActionStates {
			action := Action{Name: sdk.ToString(a.ActionName), URL: sdk.ToString(a.EntityUrl)}
			if e := a.LatestExecution; e != nil {
				action.Status, action.Summary, action.Changed = string(e.Status), sdk.ToString(e.Summary), e.LastStatusChange
				if e.ExternalExecutionUrl != nil {
					action.URL = *e.ExternalExecutionUrl
				}
				if e.ErrorDetails != nil {
					action.Error = sdk.ToString(e.ErrorDetails.Message)
				}
			}
			stage.Actions = append(stage.Actions, action)
		}
		stages = append(stages, stage)
	}
	return stages, nil
}
