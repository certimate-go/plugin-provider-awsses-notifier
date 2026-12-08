package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/certimate-go/certimate/pkg/plugin"
)

type accessConfig struct {
	Region          string `json:"region"`
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
	SessionToken    string `json:"sessionToken"`
	From            string `json:"from"`
	To              string `json:"to"`
	SenderName      string `json:"senderName"`
}

func (*server) Process(ctx context.Context, req *plugin.Request, _ *slog.Logger) (*plugin.Result, error) {
	var access accessConfig
	if req.AccessConfigJSON != "" {
		if err := json.Unmarshal([]byte(req.AccessConfigJSON), &access); err != nil {
			return nil, errors.New("invalid notification access configuration")
		}
	}

	if strings.TrimSpace(access.Region) == "" {
		return nil, errors.New("region is required")
	}
	if strings.TrimSpace(access.From) == "" {
		return nil, errors.New("from is required")
	}
	if strings.TrimSpace(access.To) == "" {
		return nil, errors.New("to is required")
	}

	if err := notify(ctx, access, req.Notify.Subject, req.Notify.Message); err != nil {
		return nil, err
	}
	return &plugin.Result{Notify: &plugin.NotifyResult{}}, nil
}

type responseStatus interface {
	HTTPStatusCode() int
}

var regionPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)+-[0-9]+$`)

func notify(ctx context.Context, access accessConfig, subject, message string) error {
	if !regionPattern.MatchString(access.Region) {
		return errors.New("invalid AWS region")
	}
	from, err := mail.ParseAddress(access.From)
	if err != nil {
		return errors.New("invalid sender address")
	}
	if access.SenderName != "" {
		from.Name = access.SenderName
	}
	recipients, err := mail.ParseAddressList(access.To)
	if err != nil {
		return errors.New("invalid recipient address")
	}
	to := make([]string, 0, len(recipients))
	for _, recipient := range recipients {
		to = append(to, recipient.Address)
	}

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	options := []func(*config.LoadOptions) error{config.WithRegion(access.Region)}
	if access.AccessKeyID != "" || access.SecretAccessKey != "" || access.SessionToken != "" {
		if access.AccessKeyID == "" || access.SecretAccessKey == "" {
			return errors.New("both the AWS access key ID and secret access key are required")
		}
		options = append(options, config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			access.AccessKeyID, access.SecretAccessKey, access.SessionToken,
		)))
	}
	cfg, err := config.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return errors.New("could not load AWS configuration")
	}
	client := sesv2.NewFromConfig(cfg, func(options *sesv2.Options) {
		options.Retryer = aws.NopRetryer{}
	})
	_, err = client.SendEmail(ctx, &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(from.String()),
		Destination:      &types.Destination{ToAddresses: to},
		Content: &types.EmailContent{Simple: &types.Message{
			Subject: &types.Content{Data: aws.String(subject), Charset: aws.String("UTF-8")},
			Body:    &types.Body{Text: &types.Content{Data: aws.String(message), Charset: aws.String("UTF-8")}},
		}},
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var status responseStatus
		if errors.As(err, &status) && status.HTTPStatusCode() > 0 {
			return fmt.Errorf("Amazon SES returned HTTP %d", status.HTTPStatusCode())
		}
		return errors.New("Amazon SES could not send the email")
	}
	return nil
}
