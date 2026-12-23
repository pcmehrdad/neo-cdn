//go:build ignore

// Smoke client using AWS SDK v2 against a running NeoCDN (path-style).
// Usage: go run ./scripts/s3smoke.go
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func main() {
	endpoint := env("NEOCDN_ENDPOINT", "http://127.0.0.1:4101")
	region := env("AWS_DEFAULT_REGION", "us-east-1")
	ak := env("AWS_ACCESS_KEY_ID", "dev-access")
	sk := env("AWS_SECRET_ACCESS_KEY", "dev-secret-change-me")
	bucket := env("NEOCDN_BUCKET", "mybucket")

	client := s3.New(s3.Options{
		Region:       region,
		Credentials:  credentials.NewStaticCredentialsProvider(ak, sk, ""),
		BaseEndpoint: aws.String(endpoint),
		UsePathStyle: true,
	})

	ctx := context.Background()
	key := "2024/sdk-smoke.txt"
	body := "hello from aws-sdk-go-v2"
	_, err := client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
		Body:   strings.NewReader(body),
	})
	must(err)
	fmt.Println("put ok", key)

	out, err := client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	must(err)
	buf := make([]byte, 64)
	n, _ := out.Body.Read(buf)
	_ = out.Body.Close()
	fmt.Println("get ok", string(buf[:n]))

	list, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket: aws.String(bucket),
		Prefix: aws.String("2024/"),
	})
	must(err)
	fmt.Println("list count", aws.ToInt32(list.KeyCount))
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
