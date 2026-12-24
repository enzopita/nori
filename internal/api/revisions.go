package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/project"
	"github.com/enzopita/nori/internal/store"
)

// MadeRevision describes a revision, with how it came to be.
type MadeRevision struct {
	Revision
	Action          OperationAction `json:"action" doc:"What the operation that made the revision did to the app"`
	BackTo          int64           `json:"back_to,omitempty" doc:"Number of the older revision that this one repeats, if the app went back to one"`
	User            string          `json:"user" doc:"Name of the user who started that operation"`
	AccessTokenName string          `json:"access_token_name" doc:"Name that the access token of that user had"`
	Image           string          `json:"image" doc:"Exact version of the image"`
}

func madeRevisionOf(r store.MadeRevision) MadeRevision {
	return MadeRevision{
		Revision: revisionOf(r.Revision), Action: OperationAction(r.Action), BackTo: r.BackTo, User: r.User,
		AccessTokenName: r.AccessTokenName, Image: r.Image,
	}
}

// Revisions lists the revisions of an app.
type Revisions struct {
	Revisions []MadeRevision `json:"revisions" doc:"Revisions, by number. The last one is the current one. There is none while the app is being created"`
}

// WholeRevision describes all of a revision.
type WholeRevision struct {
	MadeRevision
	Document app.Document     `json:"document" doc:"What the app was"`
	Volumes  []RevisionVolume `json:"volumes" doc:"Which volume was in each folder of the app, also the ones that nobody chose"`
}

// RevisionVolume describes a volume that an app has or had in a revision.
type RevisionVolume struct {
	AppVolume
	Deleted bool `json:"deleted" doc:"Whether the volume was deleted since, with its data. The app cannot go back to the revision then"`
}

func wholeRevisionOf(r store.WholeRevision) WholeRevision {
	return WholeRevision{
		MadeRevision: madeRevisionOf(r.MadeRevision), Document: r.Document,
		Volumes: each(r.Volumes, func(v store.RevisionVolume) RevisionVolume {
			return RevisionVolume{AppVolume: appVolumeOf(v.PlacedVolume), Deleted: v.Deleted}
		}),
	}
}

// Difference is a field that two revisions do not have in the same way.
type Difference struct {
	Field  string `json:"field" doc:"Where it is in the revision, such as document.variables.LEVEL. The field image is the exact version, and volumes./data is the volume that the app had in the folder /data, also if nobody chose it"`
	Before any    `json:"before,omitempty" doc:"What the revision to compare from has there. It is missing if that one does not have the field"`
	After  any    `json:"after,omitempty" doc:"What the other revision has there. It is missing if that one does not have the field"`
}

// RevisionDifferences says what is different between two revisions.
type RevisionDifferences struct {
	From        int64        `json:"from" doc:"Number of the revision to compare from"`
	To          int64        `json:"to" doc:"Number of the revision that is compared with it"`
	Differences []Difference `json:"differences" doc:"Fields that are not the same, by name. There is none if both have the same document, volumes and version of the image"`
}

func differencesOf(found project.Differences) []Difference {
	return append(
		each(found.Fields, func(d app.Difference) Difference { return Difference{d.Field, d.Before, d.After} }),
		each(found.Volumes, func(d project.VolumeDifference) Difference {
			volumes := Difference{Field: "volumes." + d.Folder}
			if d.Before != nil {
				volumes.Before = appVolumeOf(*d.Before)
			}
			if d.After != nil {
				volumes.After = appVolumeOf(*d.After)
			}
			return volumes
		})...)
}

func (r routes) registerRevisions() {
	const path = ProjectsPath + "/{project}/apps/{app}/revisions"
	type listResponse struct{ Body Revisions }
	register(r.api, huma.Operation{
		OperationID: "list-revisions",
		Method:      http.MethodGet,
		Path:        path,
		Summary:     "List the revisions of an app, without their documents",
	}, []failure{projectNotFound, appNotFound}, func(ctx context.Context, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		App     AppName     `path:"app" doc:"Name of the app"`
	},
	) (*listResponse, error) {
		found, err := r.projects.Revisions(ctx, identityFrom(ctx), string(request.Project), string(request.App))
		if err != nil {
			return nil, err
		}
		return &listResponse{Body: Revisions{Revisions: each(found, madeRevisionOf)}}, nil
	})

	type showResponse struct{ Body WholeRevision }
	register(r.api, huma.Operation{
		OperationID: "get-revision",
		Method:      http.MethodGet,
		Path:        path + "/{revision}",
		Summary:     "Show all of a revision",
	}, []failure{projectNotFound, appNotFound, revisionNotFound}, func(ctx context.Context, request *struct {
		Project  ProjectName `path:"project" doc:"Name of the project"`
		App      AppName     `path:"app" doc:"Name of the app"`
		Revision int64       `path:"revision" minimum:"1" doc:"Number of the revision"`
	},
	) (*showResponse, error) {
		found, err := r.projects.Revision(ctx, identityFrom(ctx), string(request.Project), string(request.App), request.Revision)
		if err != nil {
			return nil, err
		}
		return &showResponse{Body: wholeRevisionOf(found)}, nil
	})

	type compareResponse struct{ Body RevisionDifferences }
	register(r.api, huma.Operation{
		OperationID: "compare-revisions",
		Method:      http.MethodGet,
		Path:        path + "/{revision}/differences",
		Summary:     "Show what is different between two revisions",
	}, []failure{projectNotFound, appNotFound, revisionNotFound}, func(ctx context.Context, request *struct {
		Project  ProjectName `path:"project" doc:"Name of the project"`
		App      AppName     `path:"app" doc:"Name of the app"`
		Revision int64       `path:"revision" minimum:"1" doc:"Number of the revision that is compared"`
		From     int64       `query:"from" required:"true" minimum:"1" doc:"Number of the revision to compare from, which can be older or newer"`
	},
	) (*compareResponse, error) {
		found, err := r.projects.CompareRevisions(ctx, identityFrom(ctx), string(request.Project), string(request.App), request.From, request.Revision)
		if err != nil {
			return nil, err
		}
		return &compareResponse{Body: RevisionDifferences{
			From: request.From, To: request.Revision,
			Differences: differencesOf(found),
		}}, nil
	})
}
