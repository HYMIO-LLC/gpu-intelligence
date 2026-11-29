package main

import (
    "context"
    "fmt"
    "log"
    "time"

    "github.com/HYMIO-LLC/gpu-intelligence/operator/internal/telemetry"
)

func main() {
    client := telemetry.NewPrometheusClient("http://localhost:9090")

    ctx, cancel := context.WithTimeout(
        context.Background(),
        10*time.Second,
    )
    defer cancel()

    samples, err := client.FetchNode(
        ctx,
        "hymio-dev-control-plane",
    )
    if err != nil {
        log.Fatal(err)
    }

    if len(samples) == 0 {
        log.Fatal("No GPU samples returned")
    }

    fmt.Printf("Found %d GPU(s)\n", len(samples))

    for _, s := range samples {
        fmt.Println("Node:", s.NodeName)
        fmt.Println("GPU UUID:", s.GPUUUID)

        if s.TemperatureCelsius != nil {
            fmt.Printf(
                "Temperature: %.1f Celsius\n",
                s.TemperatureCelsius.Value,
            )
        }

        if s.UtilizationPercent != nil {
            fmt.Printf(
                "Utilization: %.1f%%\n",
                s.UtilizationPercent.Value,
            )
        }

        if s.MemoryUsedMiB != nil {
            fmt.Printf(
                "Memory Used: %.1f MiB\n",
                s.MemoryUsedMiB.Value,
            )
        }
    }
}
