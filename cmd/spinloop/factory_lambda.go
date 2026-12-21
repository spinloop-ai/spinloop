package main

import (
	"os"

	"github.com/aws/aws-lambda-go/lambdaurl"
	"github.com/spinloop-ai/spinloop/internal/factory"
)

// factoryLambdaEnvVar marks the hosted factory API function. It is distinct
// from the gateway marker: the custom runtime invokes both binaries with no
// command name, and the factory must be selected before the gateway branch.
const factoryLambdaEnvVar = "SPINLOOP_FACTORY_LAMBDA"

func isFactoryLambda() bool { return os.Getenv(factoryLambdaEnvVar) == "1" }

// runFactoryLambda serves the durable factory API through the Lambda Function
// URL adapter. It deliberately does not call runFactoryCommand: that path owns
// a listener, a foreground loop and local child processes, none of which belongs
// in the stateless API function.
func runFactoryLambda() error {
	h, err := factory.NewHostedHandlerFromEnvironment()
	if err != nil {
		return err
	}
	lambdaurl.Start(h)
	return nil
}
